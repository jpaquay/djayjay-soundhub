package outputs

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

const (
	soapEnvNS = "http://schemas.xmlsoap.org/soap/envelope/"
	avtURN    = "urn:schemas-upnp-org:service:AVTransport:1"
	rcURN     = "urn:schemas-upnp-org:service:RenderingControl:1"
	zgtURN    = "urn:schemas-upnp-org:service:ZoneGroupTopology:1"
	ssdpAddr  = "239.255.255.250:1900"
	ssdpST    = "urn:schemas-upnp-org:device:ZonePlayer:1"
)

var (
	ErrSonosUnavailable = errors.New("outputs: sonos controller unavailable")
	ErrSonosSSRFBlocked = errors.New("outputs: target IP blocked by private-LAN SSRF policy")
	ErrSonosNotAllowed  = errors.New("outputs: target IP not in allowlist")
	ErrSonosUnknownRoom = errors.New("outputs: unknown sonos target")
)

// HTTPPostFunc allows unit tests to stub Sonos SOAP HTTP POST calls.
type HTTPPostFunc func(ctx context.Context, rawURL string, headers map[string]string, body []byte) ([]byte, error)

// SonosConfig configures SonosClient discovery, SSRF allowlist, and SOAP transport.
type SonosConfig struct {
	Enabled          bool
	SeedIPs          []string
	AllowlistIPs     []string
	RequireAllowlist bool
	StreamBaseURL    string
	Timeout          time.Duration
	StateTTL         time.Duration
	HTTPPost         HTTPPostFunc
}

// SonosMember describes a player inside a Sonos room or group.
type SonosMember struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IP        string `json:"ip"`
	Role      string `json:"role,omitempty"`
	Invisible bool   `json:"invisible"`
}

// SonosRoom represents a visible Sonos room/zone coordinator or member.
type SonosRoom struct {
	ID             string        `json:"id"`
	Name           string        `json:"name"`
	IP             string        `json:"ip"`
	CoordinatorID  string        `json:"coordinator_id"`
	GroupID        string        `json:"group_id"`
	Members        []SonosMember `json:"members"`
	IsCoordinator  bool          `json:"is_coordinator"`
	TransportState string        `json:"transport_state"`
	VolumePct      int           `json:"volume_pct"`
	Muted          bool          `json:"muted"`
	CurrentURI     string        `json:"current_uri"`
}

// SonosGroup represents a Sonos ZoneGroup topology entry.
type SonosGroup struct {
	ID              string        `json:"id"`
	CoordinatorID   string        `json:"coordinator_id"`
	CoordinatorName string        `json:"coordinator_name"`
	MemberIDs       []string      `json:"member_ids"`
	Members         []SonosMember `json:"members"`
}

// SonosSnapshot holds cached Sonos topology and room states.
type SonosSnapshot struct {
	Available bool         `json:"available"`
	Rooms     []SonosRoom  `json:"rooms"`
	Groups    []SonosGroup `json:"groups"`
	Warnings  []string     `json:"warnings,omitempty"`
	UpdatedAt time.Time    `json:"updated_at"`
	Stale     bool         `json:"stale"`
}

// SonosStopResult reports whether Stop halted playback or skipped foreign media.
type SonosStopResult struct {
	OK             bool   `json:"ok"`
	SkippedForeign bool   `json:"skipped_foreign_media"`
	CurrentURI     string `json:"current_uri,omitempty"`
	CoordinatorID  string `json:"coordinator_id"`
}

// SonosClient is a pure-Go UPnP SSDP + SOAP controller for Sonos speakers
// protected by strict XML escaping and private-LAN-only SSRF guards.
type SonosClient struct {
	enabled          bool
	seedIPs          []string
	allowlist        map[string]struct{}
	requireAllowlist bool
	streamBaseURL    string
	timeout          time.Duration
	stateTTL         time.Duration
	httpClient       *http.Client
	httpPost         HTTPPostFunc

	mu          sync.RWMutex
	lastRefresh time.Time
	rooms       []SonosRoom
	groups      []SonosGroup
	warnings    []string
}

// NewSonosClient builds a SonosClient using security.SafeOutboundDialer(true)
// for private-LAN-only outbound SOAP HTTP calls.
func NewSonosClient(cfg SonosConfig) *SonosClient {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 2500 * time.Millisecond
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

	allowMap := make(map[string]struct{})
	for _, raw := range cfg.AllowlistIPs {
		if norm, err := normalizeLANIP(raw); err == nil {
			allowMap[norm] = struct{}{}
		}
	}
	var seeds []string
	for _, raw := range cfg.SeedIPs {
		if norm, err := normalizeLANIP(raw); err == nil {
			seeds = append(seeds, norm)
		}
	}

	return &SonosClient{
		enabled:          cfg.Enabled || len(seeds) > 0 || len(allowMap) > 0,
		seedIPs:          seeds,
		allowlist:        allowMap,
		requireAllowlist: cfg.RequireAllowlist,
		streamBaseURL:    strings.TrimRight(strings.TrimSpace(cfg.StreamBaseURL), "/"),
		timeout:          timeout,
		stateTTL:         stateTTL,
		httpClient:       client,
		httpPost:         cfg.HTTPPost,
	}
}

// Available reports whether Sonos discovery/control is enabled.
func (c *SonosClient) Available() bool {
	return c.enabled
}

// ValidateTargetIP enforces private-LAN-only SSRF validation and optional allowlist checks.
func (c *SonosClient) ValidateTargetIP(rawIP string) (string, error) {
	norm, err := normalizeLANIP(rawIP)
	if err != nil {
		return "", err
	}
	if len(c.allowlist) > 0 {
		if _, ok := c.allowlist[norm]; !ok {
			return "", fmt.Errorf("%w: %s", ErrSonosNotAllowed, norm)
		}
	} else if c.requireAllowlist {
		return "", fmt.Errorf("%w: allowlist empty for %s", ErrSonosNotAllowed, norm)
	}
	return norm, nil
}

func normalizeLANIP(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "[") {
		if end := strings.IndexByte(s, ']'); end > 1 {
			s = s[1:end]
		}
	}
	if zone := strings.IndexByte(s, '%'); zone >= 0 {
		s = s[:zone]
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return "", fmt.Errorf("%w: invalid IP %q", ErrSonosSSRFBlocked, raw)
	}
	addr = addr.Unmap()
	ip := net.IP(addr.AsSlice())
	if !security.IsPrivateLANIP(ip) {
		return "", fmt.Errorf("%w: non-private IP %s", ErrSonosSSRFBlocked, addr.String())
	}
	return addr.String(), nil
}

// EscapeXML escapes dynamic SOAP/DIDL-Lite text strictly using html.EscapeString.
func EscapeXML(v string) string {
	return html.EscapeString(v)
}

// ContentTypeForURI infers an exact Sonos-friendly MIME type from the stream URI path.
func ContentTypeForURI(rawURI string) string {
	path := strings.TrimSpace(rawURI)
	if u, err := url.Parse(path); err == nil && u.Path != "" {
		path = u.Path
	}
	lower := strings.ToLower(path)
	switch {
	case strings.HasSuffix(lower, ".mp3"):
		return "audio/mpeg"
	case strings.HasSuffix(lower, ".m4a"), strings.HasSuffix(lower, ".mp4"):
		return "audio/mp4"
	case strings.HasSuffix(lower, ".aac"):
		return "audio/aac"
	case strings.HasSuffix(lower, ".flac"):
		return "audio/flac"
	case strings.HasSuffix(lower, ".wav"):
		return "audio/wav"
	case strings.HasSuffix(lower, ".ogg"):
		return "audio/ogg"
	case strings.HasSuffix(lower, ".opus"):
		return "audio/opus"
	case strings.HasSuffix(lower, ".aiff"), strings.HasSuffix(lower, ".aif"):
		return "audio/aiff"
	default:
		return "audio/*"
	}
}

// BuildDIDLLite builds DIDL-Lite metadata XML with all dynamic values strictly escaped.
func BuildDIDLLite(uri, title string, isRadio bool) string {
	if strings.TrimSpace(title) == "" {
		title = "DJayJay SoundHub"
	}
	upnpClass := "object.item.audioItem.musicTrack"
	mime := ContentTypeForURI(uri)
	if isRadio {
		upnpClass = "object.item.audioItem.audioBroadcast"
		mime = "audio/mpeg"
	}
	protocol := "http-get:*:" + mime + ":*"
	return `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" ` +
		`xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" ` +
		`xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/">` +
		`<item id="-1" parentID="-1" restricted="1">` +
		`<dc:title>` + EscapeXML(title) + `</dc:title>` +
		`<upnp:class>` + upnpClass + `</upnp:class>` +
		`<res protocolInfo="` + protocol + `">` + EscapeXML(uri) + `</res>` +
		`</item></DIDL-Lite>`
}

// BuildSOAPEnvelope constructs an escaped UPnP SOAP envelope.
func BuildSOAPEnvelope(serviceURN, action, paramsXML string) []byte {
	safeService := EscapeXML(serviceURN)
	safeAction := EscapeXML(action)
	return []byte(`<?xml version="1.0" encoding="utf-8"?>` +
		`<s:Envelope xmlns:s="` + soapEnvNS + `" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">` +
		`<s:Body>` +
		`<u:` + safeAction + ` xmlns:u="` + safeService + `">` +
		paramsXML +
		`</u:` + safeAction + `>` +
		`</s:Body>` +
		`</s:Envelope>`)
}

// DiscoverSSDP performs pure-Go UDP multicast SSDP discovery on 239.255.255.250:1900,
// returning unique private-LAN Sonos speaker IPs.
func (c *SonosClient) DiscoverSSDP(ctx context.Context, wait time.Duration) ([]string, error) {
	if wait <= 0 {
		wait = 1200 * time.Millisecond
	}
	raddr, err := net.ResolveUDPAddr("udp4", ssdpAddr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()

	msg := strings.Join([]string{
		"M-SEARCH * HTTP/1.1",
		"HOST: " + ssdpAddr,
		`MAN: "ssdp:discover"`,
		"MX: 1",
		"ST: " + ssdpST,
		"",
		"",
	}, "\r\n")
	if _, err := conn.WriteToUDP([]byte(msg), raddr); err != nil {
		return nil, err
	}

	deadline := time.Now().Add(wait)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetReadDeadline(deadline)

	seen := make(map[string]struct{})
	var found []string
	buf := make([]byte, 4096)
	for {
		if ctx.Err() != nil {
			break
		}
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				break
			}
			break
		}
		loc := extractSSDPLocation(string(buf[:n]))
		if loc == "" {
			continue
		}
		u, err := url.Parse(loc)
		if err != nil {
			continue
		}
		ip, err := c.ValidateTargetIP(u.Hostname())
		if err != nil {
			continue
		}
		if _, exists := seen[ip]; !exists {
			seen[ip] = struct{}{}
			found = append(found, ip)
		}
	}
	sort.Strings(found)
	return found, nil
}

func extractSSDPLocation(resp string) string {
	for _, line := range strings.Split(resp, "\n") {
		line = strings.TrimSpace(line)
		if len(line) > 9 && strings.EqualFold(line[:9], "LOCATION:") {
			return strings.TrimSpace(line[9:])
		}
	}
	return ""
}

func (c *SonosClient) soapCall(ctx context.Context, ip, controlPath, serviceURN, action, paramsXML string) ([]byte, error) {
	safeIP, err := c.ValidateTargetIP(ip)
	if err != nil {
		return nil, err
	}
	targetURL := fmt.Sprintf("http://%s:1400%s", safeIP, controlPath)
	envelope := BuildSOAPEnvelope(serviceURN, action, paramsXML)
	headers := map[string]string{
		"Content-Type": `text/xml; charset="utf-8"`,
		"SOAPACTION":   fmt.Sprintf(`"%s#%s"`, serviceURN, action),
	}

	var respBytes []byte
	if c.httpPost != nil {
		respBytes, err = c.httpPost(ctx, targetURL, headers, envelope)
	} else {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(envelope))
		if reqErr != nil {
			return nil, reqErr
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, doErr := c.httpClient.Do(req)
		if doErr != nil {
			return nil, doErr
		}
		defer func() { _ = resp.Body.Close() }()
		respBytes, err = io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err == nil && resp.StatusCode >= 400 {
			if faultStr := extractXMLText(respBytes, "faultstring"); faultStr != "" {
				return nil, fmt.Errorf("outputs: sonos SOAP %s fault (%d): %s", action, resp.StatusCode, faultStr)
			}
			return nil, fmt.Errorf("outputs: sonos SOAP %s HTTP %d", action, resp.StatusCode)
		}
	}
	if err != nil {
		return nil, err
	}
	if faultStr := extractXMLText(respBytes, "faultstring"); faultStr != "" {
		errCode := extractXMLText(respBytes, "errorCode")
		return nil, fmt.Errorf("outputs: sonos SOAP %s error (%s): %s", action, errCode, faultStr)
	}
	return respBytes, nil
}

// Refresh queries ZoneGroupTopology + transport + rendering state across Sonos speakers.
func (c *SonosClient) Refresh(ctx context.Context, force bool) (SonosSnapshot, error) {
	if !c.enabled {
		return SonosSnapshot{Available: false, UpdatedAt: time.Now()}, nil
	}

	c.mu.RLock()
	if !force && len(c.rooms) > 0 && time.Since(c.lastRefresh) < c.stateTTL {
		snap := c.snapshotLocked(false)
		c.mu.RUnlock()
		return snap, nil
	}
	c.mu.RUnlock()

	seeds := append([]string(nil), c.seedIPs...)
	if len(seeds) == 0 && c.httpPost == nil {
		if discovered, err := c.DiscoverSSDP(ctx, 800*time.Millisecond); err == nil {
			seeds = discovered
		}
	}

	var warnings []string
	var zgsXML []byte
	for _, seedIP := range seeds {
		resp, err := c.soapCall(ctx, seedIP, "/ZoneGroupTopology/Control", zgtURN, "GetZoneGroupState", "")
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("sonos_seed_error(%s): %v", seedIP, err))
			continue
		}
		zgsXML = resp
		break
	}

	if zgsXML == nil {
		c.mu.Lock()
		c.warnings = warnings
		if len(c.rooms) > 0 {
			snap := c.snapshotLocked(true)
			c.mu.Unlock()
			return snap, nil
		}
		c.lastRefresh = time.Now()
		c.mu.Unlock()
		return SonosSnapshot{
			Available: true,
			Warnings:  warnings,
			UpdatedAt: time.Now(),
			Stale:     len(seeds) > 0,
		}, nil
	}

	rooms, groups, err := c.parseZoneGroupState(zgsXML)
	if err != nil {
		return SonosSnapshot{Available: true, Warnings: append(warnings, err.Error()), UpdatedAt: time.Now(), Stale: true}, err
	}

	byID := make(map[string]SonosRoom, len(rooms))
	for _, r := range rooms {
		byID[r.ID] = r
	}

	type coordMedia struct {
		state string
		uri   string
	}
	coordCache := make(map[string]coordMedia)

	for i := range rooms {
		r := &rooms[i]
		cm, ok := coordCache[r.CoordinatorID]
		if !ok {
			coordRoom, exists := byID[r.CoordinatorID]
			if !exists {
				coordRoom = *r
			}
			if coordRoom.IP == "" {
				cm = coordMedia{state: "UNKNOWN"}
			} else {
				st, uri, qErr := c.queryTransportAndMedia(ctx, coordRoom.IP)
				if qErr != nil {
					warnings = append(warnings, fmt.Sprintf("sonos_transport_error(%s): %v", coordRoom.Name, qErr))
					cm = coordMedia{state: "UNKNOWN"}
				} else {
					cm = coordMedia{state: st, uri: uri}
				}
			}
			coordCache[r.CoordinatorID] = cm
		}
		r.TransportState = cm.state
		r.CurrentURI = cm.uri

		if r.IP != "" {
			vol, muted, vErr := c.queryRendering(ctx, r.IP)
			if vErr != nil {
				warnings = append(warnings, fmt.Sprintf("sonos_volume_error(%s): %v", r.Name, vErr))
			} else {
				r.VolumePct = vol
				r.Muted = muted
			}
		}
	}

	sort.Slice(rooms, func(i, j int) bool {
		ni, nj := strings.ToLower(rooms[i].Name), strings.ToLower(rooms[j].Name)
		if ni == nj {
			return rooms[i].ID < rooms[j].ID
		}
		return ni < nj
	})

	c.mu.Lock()
	c.rooms = rooms
	c.groups = groups
	c.warnings = warnings
	c.lastRefresh = time.Now()
	snap := c.snapshotLocked(false)
	c.mu.Unlock()
	return snap, nil
}

func (c *SonosClient) snapshotLocked(stale bool) SonosSnapshot {
	rooms := make([]SonosRoom, len(c.rooms))
	for i, r := range c.rooms {
		cp := r
		cp.Members = append([]SonosMember(nil), r.Members...)
		rooms[i] = cp
	}
	groups := make([]SonosGroup, len(c.groups))
	for i, g := range c.groups {
		cp := g
		cp.MemberIDs = append([]string(nil), g.MemberIDs...)
		cp.Members = append([]SonosMember(nil), g.Members...)
		groups[i] = cp
	}
	return SonosSnapshot{
		Available: c.enabled,
		Rooms:     rooms,
		Groups:    groups,
		Warnings:  append([]string(nil), c.warnings...),
		UpdatedAt: time.Now(),
		Stale:     stale,
	}
}

// Rooms returns the cached Sonos rooms snapshot.
func (c *SonosClient) Rooms() []SonosRoom {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.snapshotLocked(false).Rooms
}

// Groups returns the cached Sonos groups snapshot.
func (c *SonosClient) Groups() []SonosGroup {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.snapshotLocked(false).Groups
}

// Warnings returns any current discovery/SOAP warnings.
func (c *SonosClient) Warnings() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]string(nil), c.warnings...)
}

// HasTarget reports whether targetID exists in the known Sonos rooms.
func (c *SonosClient) HasTarget(targetID string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, r := range c.rooms {
		if r.ID == targetID {
			return true
		}
	}
	return false
}

func (c *SonosClient) resolveRoomAndCoordinator(ctx context.Context, targetID string) (SonosRoom, SonosRoom, error) {
	c.mu.RLock()
	hasRooms := len(c.rooms) > 0
	c.mu.RUnlock()
	if !hasRooms {
		_, _ = c.Refresh(ctx, true)
	}

	find := func() (SonosRoom, SonosRoom, bool) {
		c.mu.RLock()
		defer c.mu.RUnlock()
		byID := make(map[string]SonosRoom, len(c.rooms))
		for _, r := range c.rooms {
			byID[r.ID] = r
		}
		room, ok := byID[targetID]
		if !ok {
			return SonosRoom{}, SonosRoom{}, false
		}
		coord, ok := byID[room.CoordinatorID]
		if !ok {
			coord = room
		}
		return room, coord, true
	}

	if room, coord, ok := find(); ok {
		return room, coord, nil
	}
	_, _ = c.Refresh(ctx, true)
	if room, coord, ok := find(); ok {
		return room, coord, nil
	}
	return SonosRoom{}, SonosRoom{}, fmt.Errorf("%w: %s", ErrSonosUnknownRoom, targetID)
}

func (c *SonosClient) isOurStreamURI(currentURI string) bool {
	uri := strings.TrimSpace(currentURI)
	if uri == "" {
		return false
	}
	if c.streamBaseURL != "" {
		if strings.HasPrefix(uri, c.streamBaseURL+"/stream/") {
			return true
		}
		if u, err := url.Parse(c.streamBaseURL); err == nil && u.Host != "" {
			if strings.HasPrefix(uri, "x-rincon-mp3radio://"+u.Host+"/stream/") {
				return true
			}
		}
		return false
	}
	return strings.Contains(uri, "/stream/track/") || strings.Contains(uri, "/stream/live/")
}

// PlayURI sets the AVTransport URI on the target coordinator and triggers Play.
func (c *SonosClient) PlayURI(ctx context.Context, coordinatorID, rawURI, title string, isRadio bool) error {
	if !c.enabled {
		return ErrSonosUnavailable
	}
	_, coord, err := c.resolveRoomAndCoordinator(ctx, coordinatorID)
	if err != nil {
		return err
	}
	if coord.IP == "" {
		return fmt.Errorf("outputs: sonos coordinator %s has no IP", coord.ID)
	}

	targetURI := strings.TrimSpace(rawURI)
	if isRadio || strings.Contains(targetURI, "/stream/live/") {
		isRadio = true
		if strings.HasPrefix(targetURI, "http://") {
			targetURI = "x-rincon-mp3radio://" + strings.TrimPrefix(targetURI, "http://")
		} else if strings.HasPrefix(targetURI, "https://") {
			targetURI = "x-rincon-mp3radio://" + strings.TrimPrefix(targetURI, "https://")
		}
	}

	didl := BuildDIDLLite(targetURI, title, isRadio)
	params := "<InstanceID>0</InstanceID>" +
		"<CurrentURI>" + EscapeXML(targetURI) + "</CurrentURI>" +
		"<CurrentURIMetaData>" + EscapeXML(didl) + "</CurrentURIMetaData>"

	if _, err := c.soapCall(ctx, coord.IP, "/MediaRenderer/AVTransport/Control", avtURN, "SetAVTransportURI", params); err != nil {
		return err
	}
	if _, err := c.soapCall(ctx, coord.IP, "/MediaRenderer/AVTransport/Control", avtURN, "Play", "<InstanceID>0</InstanceID><Speed>1</Speed>"); err != nil {
		return err
	}

	c.mu.Lock()
	for i := range c.rooms {
		if c.rooms[i].CoordinatorID == coord.ID {
			c.rooms[i].TransportState = "PLAYING"
			c.rooms[i].CurrentURI = targetURI
		}
	}
	c.mu.Unlock()
	return nil
}

// Stop halts Sonos playback. When force is false, it calls GetMediaInfo first
// and refuses to interrupt unrelated household media.
func (c *SonosClient) Stop(ctx context.Context, targetID string, force bool) (SonosStopResult, error) {
	if !c.enabled {
		return SonosStopResult{}, ErrSonosUnavailable
	}
	_, coord, err := c.resolveRoomAndCoordinator(ctx, targetID)
	if err != nil {
		return SonosStopResult{}, err
	}
	if !force {
		raw, err := c.soapCall(ctx, coord.IP, "/MediaRenderer/AVTransport/Control", avtURN, "GetMediaInfo", "<InstanceID>0</InstanceID>")
		if err != nil {
			return SonosStopResult{}, err
		}
		currentURI := strings.TrimSpace(extractXMLText(raw, "CurrentURI"))
		if currentURI == "" {
			return SonosStopResult{OK: true, CoordinatorID: coord.ID}, nil
		}
		if !c.isOurStreamURI(currentURI) {
			return SonosStopResult{
				OK:             true,
				SkippedForeign: true,
				CurrentURI:     currentURI,
				CoordinatorID:  coord.ID,
			}, nil
		}
	}

	if _, err := c.soapCall(ctx, coord.IP, "/MediaRenderer/AVTransport/Control", avtURN, "Stop", "<InstanceID>0</InstanceID>"); err != nil {
		return SonosStopResult{}, err
	}
	c.mu.Lock()
	for i := range c.rooms {
		if c.rooms[i].CoordinatorID == coord.ID {
			c.rooms[i].TransportState = "STOPPED"
		}
	}
	c.mu.Unlock()
	return SonosStopResult{OK: true, CoordinatorID: coord.ID}, nil
}

// SetVolume sets master RenderingControl volume (0..100) for targetID.
func (c *SonosClient) SetVolume(ctx context.Context, targetID string, volumePct int) (int, error) {
	if !c.enabled {
		return 0, ErrSonosUnavailable
	}
	room, _, err := c.resolveRoomAndCoordinator(ctx, targetID)
	if err != nil {
		return 0, err
	}
	if volumePct < 0 {
		volumePct = 0
	} else if volumePct > 100 {
		volumePct = 100
	}
	params := fmt.Sprintf("<InstanceID>0</InstanceID><Channel>Master</Channel><DesiredVolume>%d</DesiredVolume>", volumePct)
	if _, err := c.soapCall(ctx, room.IP, "/MediaRenderer/RenderingControl/Control", rcURN, "SetVolume", params); err != nil {
		return 0, err
	}
	c.mu.Lock()
	for i := range c.rooms {
		if c.rooms[i].ID == room.ID {
			c.rooms[i].VolumePct = volumePct
		}
	}
	c.mu.Unlock()
	return volumePct, nil
}

// SetMute toggles RenderingControl Master mute for targetID.
func (c *SonosClient) SetMute(ctx context.Context, targetID string, muted bool) error {
	if !c.enabled {
		return ErrSonosUnavailable
	}
	room, _, err := c.resolveRoomAndCoordinator(ctx, targetID)
	if err != nil {
		return err
	}
	val := 0
	if muted {
		val = 1
	}
	params := fmt.Sprintf("<InstanceID>0</InstanceID><Channel>Master</Channel><DesiredMute>%d</DesiredMute>", val)
	if _, err := c.soapCall(ctx, room.IP, "/MediaRenderer/RenderingControl/Control", rcURN, "SetMute", params); err != nil {
		return err
	}
	c.mu.Lock()
	for i := range c.rooms {
		if c.rooms[i].ID == room.ID {
			c.rooms[i].Muted = muted
		}
	}
	c.mu.Unlock()
	return nil
}

// Group mutates Sonos grouping ("join", "leave", "join_all") and refreshes topology.
func (c *SonosClient) Group(ctx context.Context, action, coordinatorID, memberID string) (SonosSnapshot, error) {
	if !c.enabled {
		return SonosSnapshot{}, ErrSonosUnavailable
	}
	act := strings.ToLower(strings.TrimSpace(action))
	if act != "join" && act != "leave" && act != "join_all" {
		return SonosSnapshot{}, fmt.Errorf("outputs: unsupported sonos group action %q", action)
	}
	if _, err := c.Refresh(ctx, true); err != nil {
		return SonosSnapshot{}, err
	}

	switch act {
	case "join":
		if memberID == "" {
			return SonosSnapshot{}, errors.New("outputs: member_id is required for join")
		}
		coordRoom, _, err := c.resolveRoomAndCoordinator(ctx, coordinatorID)
		if err != nil {
			return SonosSnapshot{}, err
		}
		memRoom, _, err := c.resolveRoomAndCoordinator(ctx, memberID)
		if err != nil {
			return SonosSnapshot{}, err
		}
		if memRoom.ID != coordRoom.ID {
			rincon := "x-rincon:" + EscapeXML(coordRoom.ID)
			params := "<InstanceID>0</InstanceID><CurrentURI>" + rincon + "</CurrentURI><CurrentURIMetaData></CurrentURIMetaData>"
			if _, err := c.soapCall(ctx, memRoom.IP, "/MediaRenderer/AVTransport/Control", avtURN, "SetAVTransportURI", params); err != nil {
				return SonosSnapshot{}, err
			}
		}
	case "leave":
		tid := memberID
		if tid == "" {
			tid = coordinatorID
		}
		targetRoom, _, err := c.resolveRoomAndCoordinator(ctx, tid)
		if err != nil {
			return SonosSnapshot{}, err
		}
		if _, err := c.soapCall(ctx, targetRoom.IP, "/MediaRenderer/AVTransport/Control", avtURN, "BecomeCoordinatorOfStandaloneGroup", "<InstanceID>0</InstanceID>"); err != nil {
			return SonosSnapshot{}, err
		}
	case "join_all":
		coordRoom, _, err := c.resolveRoomAndCoordinator(ctx, coordinatorID)
		if err != nil {
			return SonosSnapshot{}, err
		}
		rincon := "x-rincon:" + EscapeXML(coordRoom.ID)
		params := "<InstanceID>0</InstanceID><CurrentURI>" + rincon + "</CurrentURI><CurrentURIMetaData></CurrentURIMetaData>"
		for _, r := range c.Rooms() {
			if r.ID != coordRoom.ID && r.CoordinatorID != coordRoom.ID && r.IP != "" {
				if _, err := c.soapCall(ctx, r.IP, "/MediaRenderer/AVTransport/Control", avtURN, "SetAVTransportURI", params); err != nil {
					return SonosSnapshot{}, err
				}
			}
		}
	}

	return c.Refresh(ctx, true)
}

// TransportFinished queries GetTransportInfo and reports true when STOPPED or NO_MEDIA_PRESENT.
func (c *SonosClient) TransportFinished(ctx context.Context, targetID string) bool {
	if !c.enabled {
		return false
	}
	_, coord, err := c.resolveRoomAndCoordinator(ctx, targetID)
	if err != nil || coord.IP == "" {
		return false
	}
	state, _, err := c.queryTransportAndMedia(ctx, coord.IP)
	if err != nil {
		return coord.TransportState == "STOPPED" || coord.TransportState == "NO_MEDIA_PRESENT"
	}
	c.mu.Lock()
	for i := range c.rooms {
		if c.rooms[i].CoordinatorID == coord.ID {
			c.rooms[i].TransportState = state
		}
	}
	c.mu.Unlock()
	return state == "STOPPED" || state == "NO_MEDIA_PRESENT"
}

func (c *SonosClient) queryTransportAndMedia(ctx context.Context, ip string) (string, string, error) {
	tRaw, err := c.soapCall(ctx, ip, "/MediaRenderer/AVTransport/Control", avtURN, "GetTransportInfo", "<InstanceID>0</InstanceID>")
	if err != nil {
		return "", "", err
	}
	state := strings.TrimSpace(extractXMLText(tRaw, "CurrentTransportState"))
	if state == "" {
		state = "UNKNOWN"
	}
	mRaw, err := c.soapCall(ctx, ip, "/MediaRenderer/AVTransport/Control", avtURN, "GetMediaInfo", "<InstanceID>0</InstanceID>")
	if err != nil {
		return state, "", err
	}
	uri := strings.TrimSpace(extractXMLText(mRaw, "CurrentURI"))
	return state, uri, nil
}

func (c *SonosClient) queryRendering(ctx context.Context, ip string) (int, bool, error) {
	vRaw, err := c.soapCall(ctx, ip, "/MediaRenderer/RenderingControl/Control", rcURN, "GetVolume", "<InstanceID>0</InstanceID><Channel>Master</Channel>")
	if err != nil {
		return 0, false, err
	}
	volStr := strings.TrimSpace(extractXMLText(vRaw, "CurrentVolume"))
	vol, _ := strconv.Atoi(volStr)
	if vol < 0 {
		vol = 0
	} else if vol > 100 {
		vol = 100
	}

	mRaw, err := c.soapCall(ctx, ip, "/MediaRenderer/RenderingControl/Control", rcURN, "GetMute", "<InstanceID>0</InstanceID><Channel>Master</Channel>")
	if err != nil {
		return vol, false, err
	}
	muteStr := strings.TrimSpace(extractXMLText(mRaw, "CurrentMute"))
	muted := muteStr == "1" || strings.EqualFold(muteStr, "true")
	return vol, muted, nil
}

func (c *SonosClient) parseZoneGroupState(soapResp []byte) ([]SonosRoom, []SonosGroup, error) {
	zgsText := extractXMLText(soapResp, "CurrentZoneGroupState")
	if strings.TrimSpace(zgsText) == "" {
		zgsText = extractXMLText(soapResp, "ZoneGroupState")
	}
	if strings.TrimSpace(zgsText) == "" {
		return nil, nil, errors.New("outputs: empty ZoneGroupState")
	}

	type zgmXML struct {
		UUID      string `xml:"UUID,attr"`
		ZoneName  string `xml:"ZoneName,attr"`
		Location  string `xml:"Location,attr"`
		Invisible string `xml:"Invisible,attr"`
	}
	type zgXML struct {
		Coordinator string   `xml:"Coordinator,attr"`
		ID          string   `xml:"ID,attr"`
		Members     []zgmXML `xml:"ZoneGroupMember"`
	}
	type zgsXML struct {
		NestedGroups []zgXML `xml:"ZoneGroups>ZoneGroup"`
		DirectGroups []zgXML `xml:"ZoneGroup"`
	}

	var parsed zgsXML
	if err := xml.Unmarshal([]byte(zgsText), &parsed); err != nil {
		return nil, nil, fmt.Errorf("outputs: parse ZoneGroupState: %w", err)
	}
	parsedGroups := parsed.NestedGroups
	if len(parsedGroups) == 0 {
		parsedGroups = parsed.DirectGroups
	}

	var rooms []SonosRoom
	var groups []SonosGroup

	for _, zg := range parsedGroups {
		coordUUID := strings.TrimSpace(zg.Coordinator)
		groupID := strings.TrimSpace(zg.ID)

		var rawMembers []SonosMember
		var visible []SonosMember
		satByZone := make(map[string][]SonosMember)

		for _, zm := range zg.Members {
			uuid := strings.TrimSpace(zm.UUID)
			name := strings.TrimSpace(zm.ZoneName)
			if name == "" {
				name = uuid
			}
			var memberIP string
			if u, err := url.Parse(strings.TrimSpace(zm.Location)); err == nil && u.Hostname() != "" {
				if norm, err := normalizeLANIP(u.Hostname()); err == nil {
					memberIP = norm
				}
			}
			inv := strings.EqualFold(zm.Invisible, "1") || strings.EqualFold(zm.Invisible, "true")
			m := SonosMember{
				ID:        uuid,
				Name:      name,
				IP:        memberIP,
				Invisible: inv,
			}
			rawMembers = append(rawMembers, m)
			if inv {
				m.Role = "satellite"
				satByZone[name] = append(satByZone[name], m)
			} else {
				visible = append(visible, m)
			}
		}

		var groupMemberIDs []string
		var coordName string
		for _, vm := range visible {
			isCoord := vm.ID == coordUUID || (coordUUID == "" && len(visible) == 1)
			effectiveCoord := coordUUID
			if effectiveCoord == "" {
				effectiveCoord = vm.ID
			}
			if isCoord {
				coordName = vm.Name
			}
			role := "member"
			if isCoord {
				role = "coordinator"
			}
			roomMembers := []SonosMember{{
				ID:        vm.ID,
				Name:      vm.Name,
				IP:        vm.IP,
				Role:      role,
				Invisible: false,
			}}
			roomMembers = append(roomMembers, satByZone[vm.Name]...)
			groupMemberIDs = append(groupMemberIDs, vm.ID)
			rooms = append(rooms, SonosRoom{
				ID:             vm.ID,
				Name:           vm.Name,
				IP:             vm.IP,
				CoordinatorID:  effectiveCoord,
				GroupID:        groupID,
				Members:        roomMembers,
				IsCoordinator:  isCoord,
				TransportState: "UNKNOWN",
			})
		}

		if groupID != "" || coordUUID != "" {
			gid := groupID
			if gid == "" {
				gid = coordUUID
			}
			groups = append(groups, SonosGroup{
				ID:              gid,
				CoordinatorID:   coordUUID,
				CoordinatorName: coordName,
				MemberIDs:       groupMemberIDs,
				Members:         rawMembers,
			})
		}
	}

	return rooms, groups, nil
}

func extractXMLText(doc []byte, localName string) string {
	dec := xml.NewDecoder(bytes.NewReader(doc))
	for {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == localName {
			var text string
			if err := dec.DecodeElement(&text, &se); err == nil {
				return text
			}
			return ""
		}
	}
}
