package sources

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

const (
	dlnaSSDPAddr = "239.255.255.250:1900"
	dlnaST       = "urn:schemas-upnp-org:device:MediaServer:1"
	mdnsAddr     = "224.0.0.251:5353"
)

type dlnaServerEntry struct {
	ID         string
	Name       string
	ControlURL string
	BaseURL    string
}

// LANDiscovery performs bounded SSDP UPnP/DLNA, mDNS/Navidrome, and local Music folder discovery
// strictly in local mode (always disabled in cloud mode).
type LANDiscovery struct {
	enabled           bool
	allowTestLoopback bool
	musicDirs         []string
	httpClient        *http.Client
	subsonic          *SubsonicManager
	streamTokens      *StreamTokenRegistry

	mu          sync.RWMutex
	dlnaServers map[string]dlnaServerEntry
}

// NewLANDiscovery creates a LANDiscovery scanner.
func NewLANDiscovery(enabled bool, musicDirs []string, sub *SubsonicManager) *LANDiscovery {
	return &LANDiscovery{
		enabled:      enabled,
		musicDirs:    append([]string(nil), musicDirs...),
		httpClient:   newSSRFProtectedClient(true, false, 1500*time.Millisecond),
		subsonic:     sub,
		streamTokens: NewStreamTokenRegistry("dlna_"),
		dlnaServers:  make(map[string]dlnaServerEntry),
	}
}

func (d *LANDiscovery) Enabled() bool {
	return d != nil && d.enabled
}

// Discover scans local loopback/LAN for plug-and-play Subsonic/Navidrome, UPnP/DLNA MediaServers, and local music folders.
func (d *LANDiscovery) Discover(ctx context.Context) ([]DiscoveredServer, error) {
	if !d.Enabled() {
		return nil, ErrDisabled
	}
	scanCtx, cancel := context.WithTimeout(ctx, 1300*time.Millisecond)
	defer cancel()

	var (
		mu      sync.Mutex
		results []DiscoveredServer
		seen    = make(map[string]bool)
		wg      sync.WaitGroup
	)

	add := func(srv DiscoveredServer) {
		mu.Lock()
		defer mu.Unlock()
		key := srv.Kind + ":" + srv.URL + ":" + srv.Name
		if seen[key] {
			return
		}
		seen[key] = true
		results = append(results, srv)
	}

	// 1. Check active Subsonic / Navidrome if connected, plus common local Navidrome port 4533
	if d.subsonic != nil {
		st := d.subsonic.Status()
		if st.Connected {
			add(DiscoveredServer{
				ID:            "subsonic-connected",
				Name:          fmt.Sprintf("Navidrome / Subsonic (%s)", st.Host),
				Kind:          "subsonic",
				URL:           st.URL,
				Host:          st.Host,
				DiscoveredVia: "configured",
				Browseable:    true,
				Connected:     true,
			})
		}
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		d.probeLoopbackNavidrome(scanCtx, add)
	}()

	// 2. SSDP M-SEARCH for UPnP / DLNA MediaServer:1
	wg.Add(1)
	go func() {
		defer wg.Done()
		d.probeSSDP(scanCtx, add)
	}()

	// 3. mDNS browse for _subsonic._tcp.local.
	wg.Add(1)
	go func() {
		defer wg.Done()
		d.probeMDNS(scanCtx, add)
	}()

	// 4. Local Music directories
	for _, dir := range d.musicDirs {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			add(DiscoveredServer{
				ID:            "local-dir-" + sanitizeLabel(filepath.Base(dir), 32),
				Name:          "Local Folder: " + filepath.Base(dir),
				Kind:          "local_dir",
				URL:           dir,
				DiscoveredVia: "config",
				Browseable:    false,
			})
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		musicDir := filepath.Join(home, "Music")
		if info, serr := os.Stat(musicDir); serr == nil && info.IsDir() {
			add(DiscoveredServer{
				ID:            "local-home-music",
				Name:          "Local ~/Music Folder",
				Kind:          "local_dir",
				URL:           musicDir,
				DiscoveredVia: "home_dir",
				Browseable:    false,
			})
		}
	}

	wg.Wait()
	return results, nil
}

func (d *LANDiscovery) probeLoopbackNavidrome(ctx context.Context, add func(DiscoveredServer)) {
	probeCtx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, "http://127.0.0.1:4533/rest/ping.view?v=1.16.1&c=djayjay-soundhub&f=json", nil)
	if err != nil {
		return
	}
	// Loopback explicit probe (separate from SSRF dialer which blocks loopback)
	client := &http.Client{Timeout: 400 * time.Millisecond}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		add(DiscoveredServer{
			ID:            "navidrome-local-4533",
			Name:          "Local Navidrome (127.0.0.1:4533)",
			Kind:          "subsonic",
			URL:           "http://127.0.0.1:4533",
			Host:          "127.0.0.1",
			Port:          4533,
			DiscoveredVia: "local_port",
			Browseable:    true,
		})
	}
}

func (d *LANDiscovery) probeSSDP(ctx context.Context, add func(DiscoveredServer)) {
	raddr, err := net.ResolveUDPAddr("udp4", dlnaSSDPAddr)
	if err != nil {
		return
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return
	}
	defer conn.Close()

	msg := strings.Join([]string{
		"M-SEARCH * HTTP/1.1",
		"HOST: " + dlnaSSDPAddr,
		`MAN: "ssdp:discover"`,
		"MX: 1",
		"ST: " + dlnaST,
		"",
		"",
	}, "\r\n")
	if _, err := conn.WriteToUDP([]byte(msg), raddr); err != nil {
		return
	}

	deadline := time.Now().Add(900 * time.Millisecond)
	if dline, ok := ctx.Deadline(); ok && dline.Before(deadline) {
		deadline = dline
	}
	_ = conn.SetReadDeadline(deadline)

	locs := make(map[string]bool)
	buf := make([]byte, 4096)
	for len(locs) < 12 {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			break
		}
		loc := extractHeaderLine(string(buf[:n]), "LOCATION")
		if loc != "" && !locs[loc] {
			locs[loc] = true
		}
	}

	for loc := range locs {
		if ctx.Err() != nil {
			return
		}
		if srv := d.inspectUPnPDevice(ctx, loc); srv != nil {
			add(*srv)
		}
	}
}

func (d *LANDiscovery) inspectUPnPDevice(ctx context.Context, locationURL string) *DiscoveredServer {
	u, err := url.Parse(strings.TrimSpace(locationURL))
	if err != nil || !strings.EqualFold(u.Scheme, "http") || u.Hostname() == "" {
		return nil
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !security.IsPrivateLANIP(ip) {
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil
	}
	resp, err := d.httpClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return nil
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil
	}

	name, controlPath := parseUPnPDeviceXML(body)
	if controlPath == "" {
		return nil
	}
	ctrlU, err := u.Parse(controlPath)
	if err != nil || ctrlU.Host != u.Host {
		return nil
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 {
		port = 80
	}
	if name == "" {
		name = "DLNA Media Server (" + u.Hostname() + ")"
	}
	srvID := d.streamTokens.Put(ctrlU.String(), u.Scheme+"://"+u.Host)
	d.mu.Lock()
	d.dlnaServers[srvID] = dlnaServerEntry{
		ID:         srvID,
		Name:       name,
		ControlURL: ctrlU.String(),
		BaseURL:    u.Scheme + "://" + u.Host,
	}
	d.mu.Unlock()

	return &DiscoveredServer{
		ID:            srvID,
		Name:          name,
		Kind:          "dlna",
		URL:           u.Scheme + "://" + u.Host,
		Host:          u.Hostname(),
		Port:          port,
		DiscoveredVia: "ssdp",
		Browseable:    true,
	}
}

func (d *LANDiscovery) probeMDNS(ctx context.Context, add func(DiscoveredServer)) {
	raddr, err := net.ResolveUDPAddr("udp4", mdnsAddr)
	if err != nil {
		return
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return
	}
	defer conn.Close()

	pkt := buildMDNSPTRQuery("_subsonic._tcp.local")
	if _, err := conn.WriteToUDP(pkt, raddr); err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(700 * time.Millisecond))

	buf := make([]byte, 2048)
	for i := 0; i < 6; i++ {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil || src == nil {
			break
		}
		if !security.IsPrivateLANIP(src.IP) {
			continue
		}
		if strings.Contains(strings.ToLower(string(buf[:n])), "subsonic") {
			add(DiscoveredServer{
				ID:            "mdns-" + src.IP.String(),
				Name:          "Subsonic / Navidrome (" + src.IP.String() + ")",
				Kind:          "subsonic",
				URL:           fmt.Sprintf("http://%s:4533", src.IP.String()),
				Host:          src.IP.String(),
				Port:          4533,
				DiscoveredVia: "mdns",
				Browseable:    true,
			})
		}
	}
}

func buildMDNSPTRQuery(service string) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00})
	for _, lbl := range strings.Split(strings.TrimSuffix(service, "."), ".") {
		if lbl == "" || len(lbl) > 63 {
			continue
		}
		buf.WriteByte(byte(len(lbl)))
		buf.WriteString(lbl)
	}
	buf.WriteByte(0x00)
	buf.Write([]byte{0x00, 0x0c, 0x00, 0x01}) // PTR, IN
	return buf.Bytes()
}

func extractHeaderLine(raw, key string) string {
	want := strings.ToUpper(key) + ":"
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if len(trimmed) > len(want) && strings.EqualFold(trimmed[:len(want)], want) {
			return strings.TrimSpace(trimmed[len(want):])
		}
	}
	return ""
}

func parseUPnPDeviceXML(raw []byte) (friendlyName string, contentDirControlURL string) {
	var doc struct {
		Device struct {
			FriendlyName string `xml:"friendlyName"`
			ServiceList  struct {
				Services []struct {
					ServiceType string `xml:"serviceType"`
					ControlURL  string `xml:"controlURL"`
				} `xml:"service"`
			} `xml:"serviceList"`
		} `xml:"device"`
	}
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return "", ""
	}
	friendlyName = sanitizeLabel(doc.Device.FriendlyName, 96)
	for _, svc := range doc.Device.ServiceList.Services {
		if strings.Contains(svc.ServiceType, "ContentDirectory") {
			return friendlyName, strings.TrimSpace(svc.ControlURL)
		}
	}
	return friendlyName, ""
}

// DLNABrowseResult contains folders and audio items inside a DLNA ContentDirectory container.
type DLNABrowseResult struct {
	OK         bool          `json:"ok"`
	ServerID   string        `json:"server_id"`
	ServerName string        `json:"server_name"`
	ObjectID   string        `json:"object_id"`
	Containers []DLNAFolder  `json:"containers"`
	Tracks     []RemoteTrack `json:"tracks"`
}

// DLNAFolder represents a browseable folder inside a DLNA ContentDirectory.
type DLNAFolder struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	ChildCount int    `json:"child_count,omitempty"`
}

// BrowseDLNA executes a SOAP ContentDirectory Browse on a discovered serverID.
func (d *LANDiscovery) BrowseDLNA(ctx context.Context, serverID, objectID string) (*DLNABrowseResult, error) {
	if !d.Enabled() {
		return nil, ErrDisabled
	}
	d.mu.RLock()
	srv, ok := d.dlnaServers[serverID]
	d.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	if objectID == "" {
		objectID = "0"
	}
	if !isSafeID(objectID, 128) {
		return nil, ErrInvalidInput
	}

	soapBody := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">
  <s:Body>
    <u:Browse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1">
      <ObjectID>%s</ObjectID>
      <BrowseFlag>BrowseDirectChildren</BrowseFlag>
      <Filter>*</Filter>
      <StartingIndex>0</StartingIndex>
      <RequestedCount>60</RequestedCount>
      <SortCriteria></SortCriteria>
    </u:Browse>
  </s:Body>
</s:Envelope>`, html.EscapeString(objectID))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.ControlURL, strings.NewReader(soapBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header.Set("SOAPACTION", `"urn:schemas-upnp-org:service:ContentDirectory:1#Browse"`)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstreamFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: dlna SOAP HTTP %d", ErrUpstreamFailed, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBodyBytes))
	if err != nil {
		return nil, err
	}
	return d.parseDLNABrowseXML(srv, objectID, raw)
}

func (d *LANDiscovery) parseDLNABrowseXML(srv dlnaServerEntry, objectID string, raw []byte) (*DLNABrowseResult, error) {
	var env struct {
		Body struct {
			BrowseResponse struct {
				Result string `xml:"Result"`
			} `xml:"BrowseResponse"`
		} `xml:"Body"`
	}
	if err := xml.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("%w: invalid DLNA SOAP envelope", ErrUpstreamFailed)
	}

	var didl struct {
		Containers []struct {
			ID         string `xml:"id,attr"`
			ChildCount int    `xml:"childCount,attr"`
			Title      string `xml:"title"`
		} `xml:"container"`
		Items []struct {
			ID     string `xml:"id,attr"`
			Title  string `xml:"title"`
			Artist string `xml:"artist"`
			Album  string `xml:"album"`
			Res    []struct {
				ProtocolInfo string `xml:"protocolInfo,attr"`
				Duration     string `xml:"duration,attr"`
				URL          string `xml:",chardata"`
			} `xml:"res"`
		} `xml:"item"`
	}
	if err := xml.Unmarshal([]byte(env.Body.BrowseResponse.Result), &didl); err != nil {
		return nil, fmt.Errorf("%w: invalid DIDL-Lite XML", ErrUpstreamFailed)
	}

	folders := make([]DLNAFolder, 0, len(didl.Containers))
	for _, c := range didl.Containers {
		if isSafeID(c.ID, 128) {
			folders = append(folders, DLNAFolder{
				ID:         c.ID,
				Title:      sanitizeLabel(c.Title, 100),
				ChildCount: c.ChildCount,
			})
		}
	}

	tracks := make([]RemoteTrack, 0, len(didl.Items))
	for _, it := range didl.Items {
		var audioURL string
		for _, res := range it.Res {
			if strings.Contains(strings.ToLower(res.ProtocolInfo), "audio") || len(it.Res) == 1 {
				cand := strings.TrimSpace(res.URL)
				if u, err := url.Parse(cand); err == nil && strings.EqualFold(u.Scheme, "http") {
					ip := net.ParseIP(u.Hostname())
					if ip != nil && (security.IsPrivateLANIP(ip) || (d.allowTestLoopback && ip.IsLoopback())) {
						audioURL = u.String()
						break
					}
				}
			}
		}
		if audioURL == "" {
			continue
		}
		tok := d.streamTokens.Put(audioURL, srv.ID)
		title := sanitizeLabel(it.Title, 140)
		if title == "" {
			title = "DLNA Track"
		}
		artist := sanitizeLabel(it.Artist, 100)
		if artist == "" {
			artist = srv.Name
		}
		tracks = append(tracks, RemoteTrack{
			ID:             tok,
			ExternalID:     tok,
			Source:         "dlna",
			Title:          title,
			Artist:         artist,
			Album:          sanitizeLabel(it.Album, 100),
			StreamURL:      "./api/sources/dlna/stream/" + url.PathEscape(tok),
			PlayableReason: "stream_dlna",
		})
	}

	return &DLNABrowseResult{
		OK:         true,
		ServerID:   srv.ID,
		ServerName: srv.Name,
		ObjectID:   objectID,
		Containers: folders,
		Tracks:     tracks,
	}, nil
}

// OpenDLNAStream opens an HTTP stream for an opaque DLNA token registered via BrowseDLNA.
func (d *LANDiscovery) OpenDLNAStream(ctx context.Context, token string, rangeHeader string) (*http.Response, error) {
	if !d.Enabled() {
		return nil, ErrDisabled
	}
	tok := strings.TrimSpace(token)
	if !strings.HasPrefix(tok, "dlna_") || !isSafeID(tok, 64) {
		return nil, ErrInvalidInput
	}
	entry, ok := d.streamTokens.Get(tok)
	if !ok {
		return nil, ErrNotFound
	}
	u, err := url.Parse(entry.TargetURL)
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return nil, ErrInvalidInput
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || (!security.IsPrivateLANIP(ip) && !(d.allowTestLoopback && ip.IsLoopback())) {
		return nil, security.ErrSSRFBlocked
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	streamClient := *d.httpClient
	streamClient.Timeout = 0
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstreamFailed, err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: dlna stream HTTP %d", ErrUpstreamFailed, resp.StatusCode)
	}
	return resp, nil
}
