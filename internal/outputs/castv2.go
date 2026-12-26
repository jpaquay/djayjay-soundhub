package outputs

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

const (
	defaultMediaReceiverAppID = "CC1AD845"
	castV2SourceID            = "sender-0"
	castV2ReceiverDest        = "receiver-0"

	nsConnection = "urn:x-cast:com.google.cast.tp.connection"
	nsHeartbeat  = "urn:x-cast:com.google.cast.tp.heartbeat"
	nsReceiver   = "urn:x-cast:com.google.cast.receiver"
	nsMedia      = "urn:x-cast:com.google.cast.media"

	maxCastFrameBytes = 1 << 20 // 1 MiB safety limit
)

// CastDialFunc opens an encrypted CastV2 channel connection to addr (host:port).
type CastDialFunc func(ctx context.Context, addr string) (net.Conn, error)

var castReqSeq atomic.Int64

func nextCastReqID() int64 {
	return castReqSeq.Add(1)
}

type castMessage struct {
	ProtocolVersion int
	SourceID        string
	DestinationID   string
	Namespace       string
	PayloadType     int
	PayloadUTF8     string
}

func appendVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func appendProtoString(b []byte, fieldNum int, s string) []byte {
	b = appendVarint(b, uint64(fieldNum<<3|2))
	b = appendVarint(b, uint64(len(s)))
	return append(b, s...)
}

func encodeCastMessage(m castMessage) []byte {
	var b []byte
	// Field 1: protocol_version = 0 (CASTV2_1_0)
	b = appendVarint(b, 1<<3|0)
	b = appendVarint(b, uint64(m.ProtocolVersion))
	// Field 2..4: source_id, destination_id, namespace
	b = appendProtoString(b, 2, m.SourceID)
	b = appendProtoString(b, 3, m.DestinationID)
	b = appendProtoString(b, 4, m.Namespace)
	// Field 5: payload_type = 0 (STRING)
	b = appendVarint(b, 5<<3|0)
	b = appendVarint(b, uint64(m.PayloadType))
	// Field 6: payload_utf8
	if m.PayloadUTF8 != "" {
		b = appendProtoString(b, 6, m.PayloadUTF8)
	}
	return b
}

func readVarint(data []byte) (uint64, int, error) {
	var v uint64
	var shift uint
	for i := 0; i < len(data) && i < 10; i++ {
		b := data[i]
		v |= uint64(b&0x7f) << shift
		if b < 0x80 {
			return v, i + 1, nil
		}
		shift += 7
	}
	return 0, 0, errors.New("outputs: castv2 malformed varint")
}

func decodeCastMessage(raw []byte) (castMessage, error) {
	var m castMessage
	pos := 0
	for pos < len(raw) {
		tag, n, err := readVarint(raw[pos:])
		if err != nil {
			return m, err
		}
		pos += n
		fieldNum := int(tag >> 3)
		wireType := int(tag & 0x7)
		switch wireType {
		case 0: // varint
			val, vn, verr := readVarint(raw[pos:])
			if verr != nil {
				return m, verr
			}
			pos += vn
			switch fieldNum {
			case 1:
				m.ProtocolVersion = int(val)
			case 5:
				m.PayloadType = int(val)
			}
		case 2: // length-delimited
			l, ln, lerr := readVarint(raw[pos:])
			if lerr != nil {
				return m, lerr
			}
			pos += ln
			if l > uint64(len(raw)-pos) {
				return m, errors.New("outputs: castv2 truncated field")
			}
			val := raw[pos : pos+int(l)]
			pos += int(l)
			switch fieldNum {
			case 2:
				m.SourceID = string(val)
			case 3:
				m.DestinationID = string(val)
			case 4:
				m.Namespace = string(val)
			case 6:
				m.PayloadUTF8 = string(val)
			}
		case 1:
			if pos+8 > len(raw) {
				return m, errors.New("outputs: castv2 truncated fixed64")
			}
			pos += 8
		case 5:
			if pos+4 > len(raw) {
				return m, errors.New("outputs: castv2 truncated fixed32")
			}
			pos += 4
		default:
			return m, fmt.Errorf("outputs: castv2 unsupported wire type %d", wireType)
		}
	}
	return m, nil
}

func writeCastFrame(w io.Writer, msg castMessage) error {
	payload := encodeCastMessage(msg)
	if len(payload) > maxCastFrameBytes {
		return errors.New("outputs: castv2 outbound frame too large")
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(payload)))
	var buf bytes.Buffer
	buf.Grow(4 + len(payload))
	buf.Write(hdr[:])
	buf.Write(payload)
	_, err := w.Write(buf.Bytes())
	return err
}

func readCastFrame(r io.Reader) (castMessage, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return castMessage{}, err
	}
	size := binary.BigEndian.Uint32(hdr[:])
	if size == 0 || size > maxCastFrameBytes {
		return castMessage{}, fmt.Errorf("outputs: castv2 invalid frame length %d", size)
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(r, body); err != nil {
		return castMessage{}, err
	}
	return decodeCastMessage(body)
}

func (c *CastClient) dialCastDevice(ctx context.Context, dev CastDevice) (net.Conn, error) {
	if err := c.validateDeviceHost(dev.Host); err != nil {
		return nil, err
	}
	port := dev.Port
	if port <= 0 || port > 65535 {
		port = 8009
	}
	addr := net.JoinHostPort(dev.Host, strconv.Itoa(port))

	if c.castDialer != nil {
		return c.castDialer(ctx, addr)
	}

	dialer := security.SafeOutboundDialer(true)
	dialer.Timeout = c.timeout
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	// Chromecast devices present device-signed self-signed certs on port 8009.
	// SSRF safety and private-LAN allowlist checks already verified dev.Host above.
	tlsConn := tls.Client(rawConn, &tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // Local CastV2 devices use ephemeral self-signed certs.
		MinVersion:         tls.VersionTLS12,
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	return tlsConn, nil
}

type castReceiverStatus struct {
	Type      string `json:"type"`
	RequestID int64  `json:"requestId"`
	Status    struct {
		Applications []struct {
			AppID       string `json:"appId"`
			SessionID   string `json:"sessionId"`
			TransportID string `json:"transportId"`
		} `json:"applications"`
		Volume struct {
			Level *float64 `json:"level"`
			Muted *bool    `json:"muted"`
		} `json:"volume"`
	} `json:"status"`
}

type castMediaStatus struct {
	Type      string `json:"type"`
	RequestID int64  `json:"requestId"`
	Reason    string `json:"reason"`
	Status    []struct {
		MediaSessionID int64  `json:"mediaSessionId"`
		PlayerState    string `json:"playerState"`
		Media          struct {
			ContentID string `json:"contentId"`
		} `json:"media"`
	} `json:"status"`
}

func sendCastJSON(conn net.Conn, dest, namespace string, body any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return writeCastFrame(conn, castMessage{
		ProtocolVersion: 0,
		SourceID:        castV2SourceID,
		DestinationID:   dest,
		Namespace:       namespace,
		PayloadType:     0,
		PayloadUTF8:     string(raw),
	})
}

func readUntilCastResponse(ctx context.Context, conn net.Conn, wantType string, wantReqID int64) (castMessage, map[string]any, error) {
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
	}

	for {
		msg, err := readCastFrame(conn)
		if err != nil {
			return castMessage{}, nil, err
		}
		if msg.PayloadType != 0 || msg.PayloadUTF8 == "" {
			continue
		}
		var env map[string]any
		if err := json.Unmarshal([]byte(msg.PayloadUTF8), &env); err != nil {
			continue
		}
		msgType, _ := env["type"].(string)
		if msg.Namespace == nsHeartbeat && msgType == "PING" {
			_ = sendCastJSON(conn, castV2ReceiverDest, nsHeartbeat, map[string]any{"type": "PONG"})
			continue
		}
		if msgType == "CLOSE" {
			return msg, env, errors.New("outputs: cast peer closed transport")
		}
		if msgType == "LOAD_FAILED" || msgType == "INVALID_REQUEST" {
			return msg, env, fmt.Errorf("outputs: cast rejected request (%s)", msgType)
		}
		if msgType == wantType {
			if wantReqID == 0 {
				return msg, env, nil
			}
			if ridF, ok := env["requestId"].(float64); ok && (int64(ridF) == wantReqID || int64(ridF) == 0) {
				return msg, env, nil
			}
		}
	}
}

func parseCastReceiver(raw string) (castReceiverStatus, error) {
	var st castReceiverStatus
	err := json.Unmarshal([]byte(raw), &st)
	return st, err
}

func findDefaultMediaApp(st castReceiverStatus) (sessionID, transportID string, ok bool) {
	for _, app := range st.Status.Applications {
		if app.AppID == defaultMediaReceiverAppID && app.TransportID != "" {
			return app.SessionID, app.TransportID, true
		}
	}
	return "", "", false
}

func (c *CastClient) castV2PlayURI(ctx context.Context, dev CastDevice, uri, mime, title string) error {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := c.castV2PlayOnce(ctx, dev, uri, mime, title); err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return err
			}
			continue
		}
		return nil
	}
	return lastErr
}

func (c *CastClient) castV2PlayOnce(ctx context.Context, dev CastDevice, uri, mime, title string) error {
	conn, err := c.dialCastDevice(ctx, dev)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}

	if err := sendCastJSON(conn, castV2ReceiverDest, nsConnection, map[string]any{"type": "CONNECT"}); err != nil {
		return err
	}

	reqStatusID := nextCastReqID()
	if err := sendCastJSON(conn, castV2ReceiverDest, nsReceiver, map[string]any{
		"type":      "GET_STATUS",
		"requestId": reqStatusID,
	}); err != nil {
		return err
	}
	msg, _, err := readUntilCastResponse(ctx, conn, "RECEIVER_STATUS", reqStatusID)
	if err != nil {
		return err
	}
	rStat, err := parseCastReceiver(msg.PayloadUTF8)
	if err != nil {
		return err
	}

	_, transportID, running := findDefaultMediaApp(rStat)
	if !running {
		reqLaunchID := nextCastReqID()
		if err := sendCastJSON(conn, castV2ReceiverDest, nsReceiver, map[string]any{
			"type":      "LAUNCH",
			"appId":     defaultMediaReceiverAppID,
			"requestId": reqLaunchID,
		}); err != nil {
			return err
		}
		launchMsg, _, lerr := readUntilCastResponse(ctx, conn, "RECEIVER_STATUS", reqLaunchID)
		if lerr != nil {
			return lerr
		}
		rStat, err = parseCastReceiver(launchMsg.PayloadUTF8)
		if err != nil {
			return err
		}
		_, transportID, running = findDefaultMediaApp(rStat)
		if !running || transportID == "" {
			return errors.New("outputs: cast failed to launch default media receiver")
		}
	}

	if err := sendCastJSON(conn, transportID, nsConnection, map[string]any{"type": "CONNECT"}); err != nil {
		return err
	}

	streamType := "BUFFERED"
	if strings.Contains(uri, "/stream/live/") {
		streamType = "LIVE"
	}
	if strings.TrimSpace(mime) == "" {
		mime = "audio/mpeg"
	}
	if strings.TrimSpace(title) == "" {
		title = "DJayJay SoundHub"
	}

	reqLoadID := nextCastReqID()
	if err := sendCastJSON(conn, transportID, nsMedia, map[string]any{
		"type":        "LOAD",
		"requestId":   reqLoadID,
		"autoplay":    true,
		"currentTime": 0,
		"media": map[string]any{
			"contentId":   uri,
			"streamType":  streamType,
			"contentType": mime,
			"metadata": map[string]any{
				"metadataType": 3,
				"title":        title,
			},
		},
	}); err != nil {
		return err
	}
	if _, _, err := readUntilCastResponse(ctx, conn, "MEDIA_STATUS", reqLoadID); err != nil {
		return err
	}
	return nil
}

func (c *CastClient) castV2Stop(ctx context.Context, dev CastDevice, force bool) error {
	nid := normCastID(dev.ID)
	c.mu.RLock()
	activeMatch := c.activeID == nid
	c.mu.RUnlock()

	if !force && !activeMatch && c.castDialer == nil {
		return nil
	}

	conn, err := c.dialCastDevice(ctx, dev)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	if err := sendCastJSON(conn, castV2ReceiverDest, nsConnection, map[string]any{"type": "CONNECT"}); err != nil {
		return err
	}
	reqStatusID := nextCastReqID()
	if err := sendCastJSON(conn, castV2ReceiverDest, nsReceiver, map[string]any{
		"type":      "GET_STATUS",
		"requestId": reqStatusID,
	}); err != nil {
		return err
	}
	msg, _, err := readUntilCastResponse(ctx, conn, "RECEIVER_STATUS", reqStatusID)
	if err != nil {
		return err
	}
	rStat, err := parseCastReceiver(msg.PayloadUTF8)
	if err != nil {
		return err
	}
	sessionID, transportID, running := findDefaultMediaApp(rStat)
	if !running {
		return nil
	}

	if err := sendCastJSON(conn, transportID, nsConnection, map[string]any{"type": "CONNECT"}); err != nil {
		return err
	}
	reqMediaID := nextCastReqID()
	if err := sendCastJSON(conn, transportID, nsMedia, map[string]any{
		"type":      "GET_STATUS",
		"requestId": reqMediaID,
	}); err != nil {
		return err
	}
	mediaMsg, _, merr := readUntilCastResponse(ctx, conn, "MEDIA_STATUS", reqMediaID)
	var mediaSessionID int64
	if merr == nil {
		var ms castMediaStatus
		if json.Unmarshal([]byte(mediaMsg.PayloadUTF8), &ms) == nil && len(ms.Status) > 0 {
			contentID := strings.TrimSpace(ms.Status[0].Media.ContentID)
			mediaSessionID = ms.Status[0].MediaSessionID
			if !force {
				if contentID == "" || !c.isOurStreamURI(contentID) {
					return nil
				}
			}
		} else if !force {
			return nil
		}
	}

	if mediaSessionID > 0 {
		reqStopID := nextCastReqID()
		_ = sendCastJSON(conn, transportID, nsMedia, map[string]any{
			"type":           "STOP",
			"requestId":      reqStopID,
			"mediaSessionId": mediaSessionID,
		})
		_, _, _ = readUntilCastResponse(ctx, conn, "MEDIA_STATUS", reqStopID)
	}
	if force && sessionID != "" {
		reqStopAppID := nextCastReqID()
		_ = sendCastJSON(conn, castV2ReceiverDest, nsReceiver, map[string]any{
			"type":      "STOP",
			"requestId": reqStopAppID,
			"sessionId": sessionID,
		})
	}
	return nil
}

func (c *CastClient) castV2SetVolume(ctx context.Context, dev CastDevice, levelPct *int, muted *bool) error {
	conn, err := c.dialCastDevice(ctx, dev)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	if err := sendCastJSON(conn, castV2ReceiverDest, nsConnection, map[string]any{"type": "CONNECT"}); err != nil {
		return err
	}
	vol := map[string]any{}
	if levelPct != nil {
		pct := *levelPct
		if pct < 0 {
			pct = 0
		} else if pct > 100 {
			pct = 100
		}
		vol["level"] = float64(pct) / 100.0
	}
	if muted != nil {
		vol["muted"] = *muted
	}
	reqID := nextCastReqID()
	if err := sendCastJSON(conn, castV2ReceiverDest, nsReceiver, map[string]any{
		"type":      "SET_VOLUME",
		"requestId": reqID,
		"volume":    vol,
	}); err != nil {
		return err
	}
	msg, _, err := readUntilCastResponse(ctx, conn, "RECEIVER_STATUS", reqID)
	if err != nil {
		return err
	}
	if rStat, perr := parseCastReceiver(msg.PayloadUTF8); perr == nil {
		c.applyReceiverVolume(dev.ID, rStat.Status.Volume.Level, rStat.Status.Volume.Muted)
	}
	return nil
}

func (c *CastClient) applyReceiverVolume(deviceID string, level *float64, muted *bool) {
	nid := normCastID(deviceID)
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.devices {
		if normCastID(c.devices[i].ID) == nid {
			if level != nil {
				pct := int(*level*100.0 + 0.5)
				if pct < 0 {
					pct = 0
				} else if pct > 100 {
					pct = 100
				}
				c.devices[i].VolumePct = &pct
			}
			if muted != nil {
				c.devices[i].Muted = *muted
			}
		}
	}
}
