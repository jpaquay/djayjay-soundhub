package outputs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

var (
	ErrCastUnavailable = errors.New("outputs: cast bridge not configured")
	ErrCastUnknownDev  = errors.New("outputs: unknown cast device")
	ErrCastSSRFBlocked = errors.New("outputs: cast target blocked by private-LAN SSRF policy")
)

// HTTPDoFunc allows unit tests to stub Cast HTTP bridge requests.
type HTTPDoFunc func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error)

// CastConfig configures the pluggable Cast HTTP discovery bridge + CastV2 control client.
type CastConfig struct {
	BridgeURL        string
	AllowlistIPs     []string
	RequireAllowlist bool
	StreamBaseURL    string
	ControlMode      string // "", "auto", "castv2", "http"
	Timeout          time.Duration
	StateTTL         time.Duration
	HTTPDo           HTTPDoFunc
	CastDialer       CastDialFunc
}

// CastDevice describes a Chromecast target returned by the configured Cast bridge.
type CastDevice struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Model       string `json:"model"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Kind        string `json:"kind"`
	Online      bool   `json:"online"`
	State       string `json:"state"`
	CanWake     bool   `json:"can_wake"`
	Allowlisted bool   `json:"allowlisted"`
	VolumePct   *int   `json:"volume_pct,omitempty"`
	Muted       bool   `json:"muted"`
}

// CastSnapshot captures Cast availability, devices, and any drift warnings.
type CastSnapshot struct {
	Available bool         `json:"available"`
	Devices   []CastDevice `json:"devices"`
	Warnings  []string     `json:"warnings,omitempty"`
	Stale     bool         `json:"stale"`
	UpdatedAt time.Time    `json:"updated_at"`
}

// CastClient communicates with a pluggable CastBridgeURL using private-LAN SSRF protection.
type CastClient struct {
	bridgeURL        string
	available        bool
	allowlist        map[string]struct{}
	requireAllowlist bool
	streamBaseURL    string
	controlMode      string
	timeout          time.Duration
	stateTTL         time.Duration
	httpClient       *http.Client
	httpDo           HTTPDoFunc
	castDialer       CastDialFunc

	mu          sync.RWMutex
	devices     []CastDevice
	warnings    []string
	stale       bool
	lastRefresh time.Time
	activeID    string
	activeURI   string
}

// NewCastClient creates a CastClient. When cfg.BridgeURL is empty, Available() returns false
// and all operations fail gracefully without emitting bogus errors.
func NewCastClient(cfg CastConfig) *CastClient {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	stateTTL := cfg.StateTTL
	if stateTTL <= 0 {
		stateTTL = 5 * time.Second
	}

	dialer := security.SafeOutboundDialer(true)
	dialer.Timeout = timeout
	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext:         dialer.DialContext,
			DisableKeepAlives:   true,
			TLSHandshakeTimeout: timeout,
		},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	bridge := strings.TrimRight(strings.TrimSpace(cfg.BridgeURL), "/")
	avail := false
	if bridge != "" {
		if u, err := url.Parse(bridge); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			avail = true
		}
	}

	allowMap := make(map[string]struct{})
	for _, raw := range cfg.AllowlistIPs {
		if norm, err := normalizeLANIP(raw); err == nil {
			allowMap[norm] = struct{}{}
		}
	}

	return &CastClient{
		bridgeURL:        bridge,
		available:        avail,
		allowlist:        allowMap,
		requireAllowlist: cfg.RequireAllowlist,
		streamBaseURL:    strings.TrimRight(strings.TrimSpace(cfg.StreamBaseURL), "/"),
		controlMode:      strings.ToLower(strings.TrimSpace(cfg.ControlMode)),
		timeout:          timeout,
		stateTTL:         stateTTL,
		httpClient:       client,
		httpDo:           cfg.HTTPDo,
		castDialer:       cfg.CastDialer,
	}
}

func (c *CastClient) useCastV2() bool {
	switch c.controlMode {
	case "castv2":
		return true
	case "http":
		return false
	default:
		// Auto: real CastV2 TLS in production (or when CastDialer is injected),
		// HTTP bridge playback when an HTTPDo mock is injected without CastDialer.
		return c.castDialer != nil || c.httpDo == nil
	}
}

func (c *CastClient) isOurStreamURI(uri string) bool {
	u := strings.TrimSpace(uri)
	if u == "" {
		return false
	}
	if c.streamBaseURL != "" && strings.HasPrefix(u, c.streamBaseURL+"/stream/") {
		return true
	}
	return strings.Contains(u, "/stream/track/") || strings.Contains(u, "/stream/live/")
}

// Available reports whether a valid CastBridgeURL is configured.
func (c *CastClient) Available() bool {
	return c.available
}

func (c *CastClient) validateDeviceHost(host string) error {
	norm, err := normalizeLANIP(host)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCastSSRFBlocked, err)
	}
	if len(c.allowlist) > 0 {
		if _, ok := c.allowlist[norm]; !ok {
			return fmt.Errorf("%w: %s not allowlisted", ErrCastSSRFBlocked, norm)
		}
	} else if c.requireAllowlist {
		return fmt.Errorf("%w: cast allowlist is empty", ErrCastSSRFBlocked)
	}
	return nil
}

func (c *CastClient) doJSON(ctx context.Context, method, path string, reqBody any, out any) error {
	if !c.available {
		return ErrCastUnavailable
	}
	targetURL := c.bridgeURL + path
	var bodyBytes []byte
	headers := map[string]string{"Accept": "application/json"}
	if reqBody != nil {
		var err error
		bodyBytes, err = json.Marshal(reqBody)
		if err != nil {
			return err
		}
		headers["Content-Type"] = "application/json"
	}

	var status int
	var respBytes []byte
	var err error
	if c.httpDo != nil {
		status, respBytes, err = c.httpDo(ctx, method, targetURL, headers, bodyBytes)
	} else {
		var rdr io.Reader
		if bodyBytes != nil {
			rdr = bytes.NewReader(bodyBytes)
		}
		req, reqErr := http.NewRequestWithContext(ctx, method, targetURL, rdr)
		if reqErr != nil {
			return reqErr
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, doErr := c.httpClient.Do(req)
		if doErr != nil {
			return doErr
		}
		defer func() { _ = resp.Body.Close() }()
		status = resp.StatusCode
		respBytes, err = io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	}
	if err != nil {
		return err
	}
	if status >= 400 {
		return fmt.Errorf("outputs: cast bridge %s %s returned HTTP %d", method, path, status)
	}
	if out != nil && len(bytes.TrimSpace(respBytes)) > 0 {
		return json.Unmarshal(respBytes, out)
	}
	return nil
}

// Refresh fetches Cast devices from the configured bridge.
func (c *CastClient) Refresh(ctx context.Context, force bool) (CastSnapshot, error) {
	if !c.available {
		return CastSnapshot{Available: false, UpdatedAt: time.Now()}, nil
	}
	c.mu.RLock()
	if !force && len(c.devices) > 0 && time.Since(c.lastRefresh) < c.stateTTL {
		snap := c.snapshotLocked()
		c.mu.RUnlock()
		return snap, nil
	}
	c.mu.RUnlock()

	var payload struct {
		Devices []CastDevice `json:"devices"`
	}
	var warnings []string
	stale := false
	if err := c.doJSON(ctx, http.MethodGet, "/api/state", nil, &payload); err != nil {
		stale = true
		warnings = append(warnings, fmt.Sprintf("cast_bridge_unreachable: %v", err))
		c.mu.Lock()
		c.warnings = warnings
		c.stale = true
		snap := c.snapshotLocked()
		c.mu.Unlock()
		return snap, err
	}

	enriched := make([]CastDevice, 0, len(payload.Devices))
	for _, dev := range payload.Devices {
		if dev.Port == 0 {
			dev.Port = 8009
		}
		if dev.Host != "" {
			if norm, err := normalizeLANIP(dev.Host); err == nil {
				dev.Host = norm
				_, dev.Allowlisted = c.allowlist[norm]
				if len(c.allowlist) == 0 && !c.requireAllowlist {
					dev.Allowlisted = true
				}
			} else {
				dev.Allowlisted = false
			}
		}
		if dev.Online && !dev.Allowlisted {
			warnings = append(warnings, fmt.Sprintf("ip_drift_warning: Cast device %q (%s) has non-allowlisted IP %s:%d", dev.Name, dev.ID, dev.Host, dev.Port))
		}
		enriched = append(enriched, dev)
	}

	c.mu.Lock()
	prevVols := make(map[string]struct {
		vol   *int
		muted bool
	}, len(c.devices))
	for _, old := range c.devices {
		prevVols[normCastID(old.ID)] = struct {
			vol   *int
			muted bool
		}{vol: old.VolumePct, muted: old.Muted}
	}
	for i := range enriched {
		if enriched[i].VolumePct == nil {
			if prev, ok := prevVols[normCastID(enriched[i].ID)]; ok && prev.vol != nil {
				v := *prev.vol
				enriched[i].VolumePct = &v
				enriched[i].Muted = prev.muted
			}
		}
	}
	c.devices = enriched
	c.warnings = warnings
	c.stale = stale
	c.lastRefresh = time.Now()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	return snap, nil
}

// Rescan triggers bridge device discovery (when supported) and force-refreshes devices.
func (c *CastClient) Rescan(ctx context.Context) (CastSnapshot, error) {
	if !c.available {
		return CastSnapshot{Available: false, UpdatedAt: time.Now()}, ErrCastUnavailable
	}
	_ = c.doJSON(ctx, http.MethodPost, "/api/devices/rescan", map[string]any{}, nil)
	return c.Refresh(ctx, true)
}

// Wake wakes a standby Cast target via the bridge after SSRF/allowlist validation.
func (c *CastClient) Wake(ctx context.Context, deviceID string) error {
	dev, err := c.resolveAllowedDevice(ctx, deviceID)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/api/devices/%s/wake", url.PathEscape(dev.ID))
	if err := c.doJSON(ctx, http.MethodPost, path, map[string]any{}, nil); err != nil {
		return err
	}
	_, _ = c.Refresh(ctx, true)
	return nil
}

func (c *CastClient) snapshotLocked() CastSnapshot {
	return CastSnapshot{
		Available: c.available,
		Devices:   append([]CastDevice(nil), c.devices...),
		Warnings:  append([]string(nil), c.warnings...),
		Stale:     c.stale,
		UpdatedAt: time.Now(),
	}
}

// Devices returns cached Cast devices.
func (c *CastClient) Devices() []CastDevice {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]CastDevice(nil), c.devices...)
}

// Warnings returns current Cast warnings.
func (c *CastClient) Warnings() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]string(nil), c.warnings...)
}

// HasTarget checks whether deviceID exists in cached Cast devices.
func (c *CastClient) HasTarget(deviceID string) bool {
	nid := normCastID(deviceID)
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, d := range c.devices {
		if normCastID(d.ID) == nid {
			return true
		}
	}
	return false
}

func (c *CastClient) resolveAllowedDevice(ctx context.Context, deviceID string) (CastDevice, error) {
	if !c.available {
		return CastDevice{}, ErrCastUnavailable
	}
	nid := normCastID(deviceID)
	find := func() (CastDevice, bool) {
		c.mu.RLock()
		defer c.mu.RUnlock()
		for _, d := range c.devices {
			if normCastID(d.ID) == nid {
				return d, true
			}
		}
		return CastDevice{}, false
	}

	dev, ok := find()
	if !ok {
		_, _ = c.Refresh(ctx, true)
		dev, ok = find()
	}
	if !ok {
		return CastDevice{}, fmt.Errorf("%w: %s", ErrCastUnknownDev, deviceID)
	}
	if dev.Host == "" {
		return CastDevice{}, fmt.Errorf("outputs: cast device %q has no host", dev.ID)
	}
	if err := c.validateDeviceHost(dev.Host); err != nil {
		return CastDevice{}, err
	}
	return dev, nil
}

// PlayURI instructs the Cast device (via CastV2 TLS or legacy HTTP bridge) to play uri.
func (c *CastClient) PlayURI(ctx context.Context, deviceID, uri, mime, title string) error {
	dev, err := c.resolveAllowedDevice(ctx, deviceID)
	if err != nil {
		return err
	}
	if c.useCastV2() {
		if err := c.castV2PlayURI(ctx, dev, uri, mime, title); err != nil {
			return err
		}
		c.mu.Lock()
		c.activeID = normCastID(dev.ID)
		c.activeURI = uri
		c.mu.Unlock()
		return nil
	}
	streamType := "BUFFERED"
	if strings.Contains(uri, "/stream/live/") {
		streamType = "LIVE"
	}
	if title == "" {
		title = "DJayJay SoundHub"
	}
	body := map[string]any{
		"uri":         uri,
		"mime":        mime,
		"title":       title,
		"stream_type": streamType,
	}
	path := fmt.Sprintf("/api/devices/%s/play", url.PathEscape(dev.ID))
	if err := c.doJSON(ctx, http.MethodPost, path, body, nil); err != nil {
		return err
	}
	c.mu.Lock()
	c.activeID = normCastID(dev.ID)
	c.activeURI = uri
	c.mu.Unlock()
	return nil
}

// Stop stops playback on deviceID via CastV2 TLS (protecting foreign media when force=false) or bridge.
func (c *CastClient) Stop(ctx context.Context, deviceID string, force bool) error {
	dev, err := c.resolveAllowedDevice(ctx, deviceID)
	if err != nil {
		return err
	}
	if c.useCastV2() {
		if err := c.castV2Stop(ctx, dev, force); err != nil {
			return err
		}
	} else {
		path := fmt.Sprintf("/api/devices/%s/stop", url.PathEscape(dev.ID))
		if err := c.doJSON(ctx, http.MethodPost, path, map[string]any{"force": force}, nil); err != nil {
			return err
		}
	}
	c.mu.Lock()
	if c.activeID == normCastID(dev.ID) {
		c.activeID = ""
		c.activeURI = ""
	}
	c.mu.Unlock()
	return nil
}

// SetVolume updates Cast device volume (0..100).
func (c *CastClient) SetVolume(ctx context.Context, deviceID string, volumePct int) (int, error) {
	dev, err := c.resolveAllowedDevice(ctx, deviceID)
	if err != nil {
		return 0, err
	}
	if volumePct < 0 {
		volumePct = 0
	} else if volumePct > 100 {
		volumePct = 100
	}
	if c.useCastV2() {
		if err := c.castV2SetVolume(ctx, dev, &volumePct, nil); err != nil {
			return 0, err
		}
		return volumePct, nil
	}
	path := fmt.Sprintf("/api/devices/%s/volume", url.PathEscape(dev.ID))
	if err := c.doJSON(ctx, http.MethodPost, path, map[string]any{"volume_pct": volumePct}, nil); err != nil {
		return 0, err
	}
	c.applyReceiverVolume(dev.ID, floatPtr(float64(volumePct)/100.0), nil)
	return volumePct, nil
}

// SetMute updates Cast device mute state.
func (c *CastClient) SetMute(ctx context.Context, deviceID string, muted bool) error {
	dev, err := c.resolveAllowedDevice(ctx, deviceID)
	if err != nil {
		return err
	}
	if c.useCastV2() {
		return c.castV2SetVolume(ctx, dev, nil, &muted)
	}
	path := fmt.Sprintf("/api/devices/%s/volume", url.PathEscape(dev.ID))
	if err := c.doJSON(ctx, http.MethodPost, path, map[string]any{"muted": muted}, nil); err != nil {
		return err
	}
	c.applyReceiverVolume(dev.ID, nil, &muted)
	return nil
}

func floatPtr(v float64) *float64 { return &v }

// TransportFinished reports whether the active Cast device reports an IDLE/FINISHED state.
func (c *CastClient) TransportFinished(ctx context.Context, deviceID string) bool {
	if !c.available {
		return false
	}
	nid := normCastID(deviceID)
	c.mu.RLock()
	active := c.activeID == nid
	c.mu.RUnlock()
	if !active {
		return false
	}
	snap, err := c.Refresh(ctx, true)
	if err != nil {
		return false
	}
	for _, d := range snap.Devices {
		if normCastID(d.ID) == nid {
			st := strings.ToUpper(strings.TrimSpace(d.State))
			return st == "IDLE" || st == "FINISHED" || st == "STOPPED"
		}
	}
	return false
}

func normCastID(id string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(id), "-", ""))
}
