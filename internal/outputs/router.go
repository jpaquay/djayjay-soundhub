package outputs

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/events"
	"github.com/jpaquay/djayjay-soundhub/internal/media"
	"github.com/jpaquay/djayjay-soundhub/internal/stream"
)

const (
	FamilyBrowser = "browser"
	FamilySonos   = "sonos"
	FamilyCast    = "cast"

	ModeBrowser   = "browser"
	ModeDirect    = "direct"
	ModeLiveRelay = "live_relay"
)

var (
	ErrInvalidOutputFamily  = errors.New("outputs: unsupported output family")
	ErrInvalidOutputMode    = errors.New("outputs: unsupported output mode")
	ErrTargetRequired       = errors.New("outputs: target_id is required")
	ErrTransitionSuperseded = errors.New("outputs: transition superseded by newer command or panic mute")
)

// SonosDriver abstracts SonosClient for OutputRouter and unit tests.
type SonosDriver interface {
	Available() bool
	Refresh(ctx context.Context, force bool) (SonosSnapshot, error)
	Rooms() []SonosRoom
	Groups() []SonosGroup
	Warnings() []string
	HasTarget(targetID string) bool
	PlayURI(ctx context.Context, coordinatorID, rawURI, title string, isRadio bool) error
	Stop(ctx context.Context, targetID string, force bool) (SonosStopResult, error)
	SetVolume(ctx context.Context, targetID string, volumePct int) (int, error)
	SetMute(ctx context.Context, targetID string, muted bool) error
	Group(ctx context.Context, action, coordinatorID, memberID string) (SonosSnapshot, error)
	TransportFinished(ctx context.Context, targetID string) bool
}

// CastDriver abstracts CastClient for OutputRouter and unit tests.
type CastDriver interface {
	Available() bool
	Refresh(ctx context.Context, force bool) (CastSnapshot, error)
	Devices() []CastDevice
	Warnings() []string
	HasTarget(deviceID string) bool
	PlayURI(ctx context.Context, deviceID, uri, mime, title string) error
	Stop(ctx context.Context, deviceID string, force bool) error
	SetVolume(ctx context.Context, deviceID string, volumePct int) (int, error)
	SetMute(ctx context.Context, deviceID string, muted bool) error
	TransportFinished(ctx context.Context, deviceID string) bool
}

// TrackResolver resolves catalog tracks by numeric ID.
type TrackResolver func(ctx context.Context, trackID int64) (*catalog.Track, error)

// SelectRequest specifies a mutually-exclusive output routing transition.
type SelectRequest struct {
	Family     string  `json:"family"`
	TargetID   string  `json:"target_id"`
	Mode       string  `json:"mode"`
	TrackID    int64   `json:"track_id,omitempty"`
	TrackIDs   []int64 `json:"track_ids,omitempty"`
	SampleRate int     `json:"sample_rate,omitempty"`
}

// RouterState is the JSON snapshot emitted by GetState() and SSE "outputs" events.
type RouterState struct {
	ActiveFamily   string       `json:"active_family"`
	ActiveTargetID string       `json:"active_target_id,omitempty"`
	ActiveMode     string       `json:"active_mode"`
	ActiveTrackID  int64        `json:"active_track_id,omitempty"`
	MonitorMuted   bool         `json:"monitor_muted"`
	LatencyMsEst   int          `json:"latency_ms_est"`
	RelaySessionID string       `json:"relay_session_id,omitempty"`
	SonosAvailable bool         `json:"sonos_available"`
	CastAvailable  bool         `json:"cast_available"`
	RelayAvailable bool         `json:"relay_available"`
	StreamReady    bool         `json:"stream_ready"`
	SonosRooms     []SonosRoom  `json:"sonos_rooms"`
	SonosGroups    []SonosGroup `json:"sonos_groups"`
	CastDevices    []CastDevice `json:"cast_devices"`
	QueueLen       int          `json:"queue_len"`
	QueuePos       int          `json:"queue_pos"`
	Warnings       []string     `json:"warnings,omitempty"`
}

// OutputRouterConfig wires hardware drivers, stream tokens, relay, cache, and SSE bus.
type OutputRouterConfig struct {
	Sonos         SonosDriver
	Cast          CastDriver
	Relay         *stream.RelayManager
	Tokens        *stream.TokenStore
	Provider      media.Provider
	Cache         *media.LRUCache
	TrackLookup   TrackResolver
	EventBus      *events.Bus
	StreamBaseURL string
}

// OutputRouter coordinates mutually-exclusive browser | sonos | cast playback
// using an optimistic generation counter so Stop(..., panic=true) never blocks on network I/O.
type OutputRouter struct {
	sonos         SonosDriver
	cast          CastDriver
	relay         *stream.RelayManager
	tokens        *stream.TokenStore
	provider      media.Provider
	cache         *media.LRUCache
	trackLookup   TrackResolver
	eventBus      *events.Bus
	streamBaseURL string

	mu             sync.Mutex
	generation     uint64
	activeFamily   string
	activeTargetID string
	activeMode     string
	activeTrackID  int64
	monitorMuted   bool
	latencyMsEst   int
	relaySessionID string
	queue          []int64
	queuePos       int
	pinnedKeys     []string

	pollerMu   sync.Mutex
	pollerStop chan struct{}
	pollerDone chan struct{}
}

// NewOutputRouter creates an OutputRouter defaulting to browser playback.
func NewOutputRouter(cfg OutputRouterConfig) *OutputRouter {
	return &OutputRouter{
		sonos:         cfg.Sonos,
		cast:          cfg.Cast,
		relay:         cfg.Relay,
		tokens:        cfg.Tokens,
		provider:      cfg.Provider,
		cache:         cfg.Cache,
		trackLookup:   cfg.TrackLookup,
		eventBus:      cfg.EventBus,
		streamBaseURL: strings.TrimRight(strings.TrimSpace(cfg.StreamBaseURL), "/"),
		activeFamily:  FamilyBrowser,
		activeMode:    ModeBrowser,
	}
}

// GetState returns the current router state snapshot without blocking on network I/O.
func (r *OutputRouter) GetState() RouterState {
	r.mu.Lock()
	state := RouterState{
		ActiveFamily:   r.activeFamily,
		ActiveTargetID: r.activeTargetID,
		ActiveMode:     r.activeMode,
		ActiveTrackID:  r.activeTrackID,
		MonitorMuted:   r.monitorMuted,
		LatencyMsEst:   r.latencyMsEst,
		RelaySessionID: r.relaySessionID,
		RelayAvailable: r.relay != nil,
		StreamReady:    r.streamBaseURL != "",
		QueueLen:       len(r.queue),
		QueuePos:       r.queuePos,
	}
	r.mu.Unlock()

	var warnings []string
	if r.sonos != nil {
		state.SonosAvailable = r.sonos.Available()
		state.SonosRooms = r.sonos.Rooms()
		state.SonosGroups = r.sonos.Groups()
		warnings = append(warnings, r.sonos.Warnings()...)
	}
	if r.cast != nil {
		state.CastAvailable = r.cast.Available()
		state.CastDevices = r.cast.Devices()
		warnings = append(warnings, r.cast.Warnings()...)
	}
	if state.SonosRooms == nil {
		state.SonosRooms = []SonosRoom{}
	}
	if state.SonosGroups == nil {
		state.SonosGroups = []SonosGroup{}
	}
	if state.CastDevices == nil {
		state.CastDevices = []CastDevice{}
	}
	state.Warnings = warnings
	return state
}

// Select transitions playback exclusively to browser, sonos, or cast.
// Network I/O executes strictly outside the router mutex, guarded by an optimistic
// generation check so concurrent Panic Mute aborts stale in-flight transitions.
func (r *OutputRouter) Select(ctx context.Context, req SelectRequest) (RouterState, error) {
	fam := strings.ToLower(strings.TrimSpace(req.Family))
	if fam != FamilyBrowser && fam != FamilySonos && fam != FamilyCast {
		return RouterState{}, fmt.Errorf("%w: %q", ErrInvalidOutputFamily, req.Family)
	}

	if fam == FamilyBrowser {
		return r.Stop(ctx, "", false)
	}

	targetID := strings.TrimSpace(req.TargetID)
	if targetID == "" {
		return RouterState{}, ErrTargetRequired
	}
	if fam == FamilySonos && (r.sonos == nil || !r.sonos.Available()) {
		return RouterState{}, ErrSonosUnavailable
	}
	if fam == FamilyCast && (r.cast == nil || !r.cast.Available()) {
		return RouterState{}, ErrCastUnavailable
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = ModeDirect
	}
	if mode != ModeDirect && mode != ModeLiveRelay {
		return RouterState{}, fmt.Errorf("%w: %q", ErrInvalidOutputMode, req.Mode)
	}

	if mode == ModeDirect {
		return r.selectDirect(ctx, fam, targetID, req)
	}
	return r.selectLiveRelay(ctx, fam, targetID, req.SampleRate)
}

type resolvedPlayable struct {
	track     catalog.Track
	servedExt string
	mime      string
	title     string
	cacheKey  string
}

func (r *OutputRouter) resolvePlayable(ctx context.Context, trackID int64) (*resolvedPlayable, error) {
	if r.trackLookup == nil {
		return nil, errors.New("outputs: track lookup is not configured")
	}
	track, err := r.trackLookup(ctx, trackID)
	if err != nil || track == nil {
		return nil, fmt.Errorf("%w: track %d", media.ErrNotFound, trackID)
	}
	if err := media.CheckTrackPlayable(*track); err != nil {
		return nil, err
	}
	rawExt := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(track.Format)), ".")
	servedExt := rawExt
	if strings.EqualFold(track.PlayableReason, "transcode") || strings.EqualFold(track.PlayableReason, "transcode_mp3") {
		servedExt = "mp3"
	}
	if servedExt == "" {
		servedExt = "mp3"
	}
	title := strings.TrimSpace(track.Title)
	if title == "" {
		title = fmt.Sprintf("Track %d", track.ID)
	}
	if strings.TrimSpace(track.Artist) != "" {
		title = strings.TrimSpace(track.Artist) + " - " + title
	}
	return &resolvedPlayable{
		track:     *track,
		servedExt: servedExt,
		mime:      media.ContentTypeForExt(servedExt),
		title:     title,
		cacheKey:  fmt.Sprintf("track_%d.%s", track.ID, servedExt),
	}, nil
}

func (r *OutputRouter) selectDirect(ctx context.Context, fam, targetID string, req SelectRequest) (RouterState, error) {
	if r.tokens == nil {
		return RouterState{}, errors.New("outputs: token store not configured")
	}
	if r.streamBaseURL == "" {
		return RouterState{}, errors.New("outputs: stream_public_base_url is not configured")
	}
	queue := append([]int64(nil), req.TrackIDs...)
	firstID := req.TrackID
	if firstID == 0 && len(queue) > 0 {
		firstID = queue[0]
	}
	if firstID == 0 {
		return RouterState{}, errors.New("outputs: track_id or track_ids required for direct mode")
	}
	if len(queue) == 0 {
		queue = []int64{firstID}
	}
	qPos := -1
	for i, id := range queue {
		if id == firstID {
			qPos = i
			break
		}
	}
	if qPos < 0 {
		queue = append([]int64{firstID}, queue...)
		qPos = 0
	}

	playable, err := r.resolvePlayable(ctx, firstID)
	if err != nil {
		return RouterState{}, err
	}

	r.mu.Lock()
	r.generation++
	myGen := r.generation
	prevFam := r.activeFamily
	prevTarget := r.activeTargetID
	prevRelaySID := r.relaySessionID
	prevPinned := append([]string(nil), r.pinnedKeys...)
	r.pinnedKeys = nil
	r.mu.Unlock()

	r.unpinKeys(prevPinned)
	if prevRelaySID != "" && r.relay != nil {
		_ = r.relay.Stop(prevRelaySID)
	}
	if prevFam != FamilyBrowser && prevTarget != "" && (prevFam != fam || prevTarget != targetID) {
		r.stopHardware(ctx, prevFam, prevTarget, false)
	}
	if prevTarget != "" {
		r.tokens.RevokeTarget(prevTarget)
	}

	minted, err := r.tokens.Mint(targetID, stream.KindTrack, strconv.FormatInt(playable.track.ID, 10), playable.servedExt)
	if err != nil {
		return RouterState{}, err
	}
	streamURI := fmt.Sprintf("%s/stream/track/%s/%s.%s", r.streamBaseURL, minted.Token, url.PathEscape(strconv.FormatInt(playable.track.ID, 10)), url.PathEscape(playable.servedExt))

	if err := r.playOnHardware(ctx, fam, targetID, streamURI, playable.mime, playable.title, false); err != nil {
		r.tokens.Revoke(minted.Token)
		return RouterState{}, err
	}

	r.mu.Lock()
	if r.generation != myGen {
		r.mu.Unlock()
		r.tokens.Revoke(minted.Token)
		r.stopHardwareAsync(fam, targetID, true)
		return r.GetState(), ErrTransitionSuperseded
	}
	r.activeFamily = fam
	r.activeTargetID = targetID
	r.activeMode = ModeDirect
	r.activeTrackID = playable.track.ID
	r.monitorMuted = true
	r.latencyMsEst = 250
	r.relaySessionID = ""
	r.queue = queue
	r.queuePos = qPos
	r.pinnedKeys = []string{playable.cacheKey}
	r.mu.Unlock()

	if r.cache != nil {
		r.cache.Pin(playable.cacheKey)
	}
	r.prewarmNext(queue, qPos)
	state := r.GetState()
	r.publishState(state)
	return state, nil
}

func (r *OutputRouter) selectLiveRelay(ctx context.Context, fam, targetID string, sampleRate int) (RouterState, error) {
	if r.relay == nil {
		return RouterState{}, errors.New("outputs: live relay is not configured")
	}
	if r.streamBaseURL == "" {
		return RouterState{}, errors.New("outputs: stream_public_base_url is not configured")
	}
	if sampleRate == 0 {
		sampleRate = 48000
	}

	r.mu.Lock()
	r.generation++
	myGen := r.generation
	prevFam := r.activeFamily
	prevTarget := r.activeTargetID
	prevRelaySID := r.relaySessionID
	prevPinned := append([]string(nil), r.pinnedKeys...)
	r.pinnedKeys = nil
	r.mu.Unlock()

	r.unpinKeys(prevPinned)
	if prevRelaySID != "" {
		_ = r.relay.Stop(prevRelaySID)
	}
	if prevFam != FamilyBrowser && prevTarget != "" && (prevFam != fam || prevTarget != targetID) {
		r.stopHardware(ctx, prevFam, prevTarget, false)
	}
	if prevTarget != "" && r.tokens != nil {
		r.tokens.RevokeTarget(prevTarget)
	}

	sess, err := r.relay.Start(ctx, sampleRate, 2, "s16le", targetID)
	if err != nil {
		return RouterState{}, err
	}
	liveURI := fmt.Sprintf("%s%s", r.streamBaseURL, sess.StreamURLPath)
	if err := r.playOnHardware(ctx, fam, targetID, liveURI, "audio/mpeg", "DJayJay Live Mix", true); err != nil {
		_ = r.relay.Stop(sess.SessionID)
		return RouterState{}, err
	}

	r.mu.Lock()
	if r.generation != myGen {
		r.mu.Unlock()
		_ = r.relay.Stop(sess.SessionID)
		r.stopHardwareAsync(fam, targetID, true)
		return r.GetState(), ErrTransitionSuperseded
	}
	r.activeFamily = fam
	r.activeTargetID = targetID
	r.activeMode = ModeLiveRelay
	r.activeTrackID = 0
	r.monitorMuted = true
	r.latencyMsEst = 2500
	r.relaySessionID = sess.SessionID
	r.queue = nil
	r.queuePos = 0
	r.mu.Unlock()

	state := r.GetState()
	r.publishState(state)
	return state, nil
}

// Stop halts active hardware output, revokes tokens, unpins cache entries, and returns to browser.
// When panic is true (Panic Mute), it bumps the optimistic generation counter, resets state,
// revokes tokens under the lock in microseconds, and dispatches hardware stop asynchronously
// so Panic Mute NEVER blocks on network I/O!
func (r *OutputRouter) Stop(ctx context.Context, family string, panic bool) (RouterState, error) {
	famFilter := strings.ToLower(strings.TrimSpace(family))

	r.mu.Lock()
	shouldStop := panic || famFilter == "" || famFilter == r.activeFamily
	if !shouldStop {
		r.mu.Unlock()
		return r.GetState(), nil
	}
	r.generation++
	prevFam := r.activeFamily
	prevTarget := r.activeTargetID
	prevRelaySID := r.relaySessionID
	prevPinned := append([]string(nil), r.pinnedKeys...)

	r.activeFamily = FamilyBrowser
	r.activeTargetID = ""
	r.activeMode = ModeBrowser
	r.activeTrackID = 0
	r.monitorMuted = false
	r.latencyMsEst = 0
	r.relaySessionID = ""
	r.queue = nil
	r.queuePos = 0
	r.pinnedKeys = nil
	r.mu.Unlock()

	if r.tokens != nil {
		r.tokens.RevokeAll()
	}
	r.unpinKeys(prevPinned)

	if panic {
		if prevRelaySID != "" && r.relay != nil {
			go func(sid string) {
				_ = r.relay.Stop(sid)
			}(prevRelaySID)
		}
		if (prevFam == FamilySonos || prevFam == FamilyCast) && prevTarget != "" {
			r.stopHardwareAsync(prevFam, prevTarget, true)
		}
	} else {
		if prevRelaySID != "" && r.relay != nil {
			_ = r.relay.Stop(prevRelaySID)
		}
		if (prevFam == FamilySonos || prevFam == FamilyCast) && prevTarget != "" {
			r.stopHardware(ctx, prevFam, prevTarget, false)
		}
	}

	state := r.GetState()
	r.publishState(state)
	return state, nil
}

// SetVolume adjusts volume/mute on the Sonos or Cast target owning targetID.
func (r *OutputRouter) SetVolume(ctx context.Context, targetID string, volumePct *int, muted *bool) (RouterState, error) {
	if r.sonos != nil && r.sonos.Available() {
		if !r.sonos.HasTarget(targetID) {
			_, _ = r.sonos.Refresh(ctx, true)
		}
		if r.sonos.HasTarget(targetID) {
			if volumePct != nil {
				if _, err := r.sonos.SetVolume(ctx, targetID, *volumePct); err != nil {
					return RouterState{}, err
				}
			}
			if muted != nil {
				if err := r.sonos.SetMute(ctx, targetID, *muted); err != nil {
					return RouterState{}, err
				}
			}
			state := r.GetState()
			r.publishState(state)
			return state, nil
		}
	}

	if r.cast != nil && r.cast.Available() {
		if !r.cast.HasTarget(targetID) {
			_, _ = r.cast.Refresh(ctx, true)
		}
		if r.cast.HasTarget(targetID) {
			if volumePct != nil {
				if _, err := r.cast.SetVolume(ctx, targetID, *volumePct); err != nil {
					return RouterState{}, err
				}
			}
			if muted != nil {
				if err := r.cast.SetMute(ctx, targetID, *muted); err != nil {
					return RouterState{}, err
				}
			}
			state := r.GetState()
			r.publishState(state)
			return state, nil
		}
	}

	return RouterState{}, fmt.Errorf("outputs: unknown output target %q", targetID)
}

// SonosGroup forwards grouping mutations to SonosDriver and publishes updated state.
func (r *OutputRouter) SonosGroup(ctx context.Context, action, coordinatorID, memberID string) (RouterState, error) {
	if r.sonos == nil || !r.sonos.Available() {
		return RouterState{}, ErrSonosUnavailable
	}
	if _, err := r.sonos.Group(ctx, action, coordinatorID, memberID); err != nil {
		return RouterState{}, err
	}
	state := r.GetState()
	r.publishState(state)
	return state, nil
}

type castRescanner interface {
	Rescan(ctx context.Context) (CastSnapshot, error)
}

type castWaker interface {
	Wake(ctx context.Context, deviceID string) error
}

// CastRescan triggers Cast discovery refresh and publishes updated router state.
func (r *OutputRouter) CastRescan(ctx context.Context) (RouterState, error) {
	if r.cast == nil || !r.cast.Available() {
		return RouterState{}, ErrCastUnavailable
	}
	if rescanner, ok := r.cast.(castRescanner); ok {
		if _, err := rescanner.Rescan(ctx); err != nil {
			return RouterState{}, err
		}
	} else if _, err := r.cast.Refresh(ctx, true); err != nil {
		return RouterState{}, err
	}
	state := r.GetState()
	r.publishState(state)
	return state, nil
}

// CastWake wakes a standby Cast target (with bridge + SSRF allowlist verification).
func (r *OutputRouter) CastWake(ctx context.Context, deviceID string) (RouterState, error) {
	if r.cast == nil || !r.cast.Available() {
		return RouterState{}, ErrCastUnavailable
	}
	targetID := strings.TrimSpace(deviceID)
	if targetID == "" {
		return RouterState{}, ErrTargetRequired
	}
	waker, ok := r.cast.(castWaker)
	if !ok {
		return RouterState{}, errors.New("outputs: cast driver does not support wake")
	}
	if err := waker.Wake(ctx, targetID); err != nil {
		return RouterState{}, err
	}
	state := r.GetState()
	r.publishState(state)
	return state, nil
}

// AdvanceAutoQueue checks whether the active hardware direct track finished and advances Path A queue.
func (r *OutputRouter) AdvanceAutoQueue(ctx context.Context) bool {
	r.mu.Lock()
	fam := r.activeFamily
	target := r.activeTargetID
	mode := r.activeMode
	gen := r.generation
	queue := append([]int64(nil), r.queue...)
	pos := r.queuePos
	r.mu.Unlock()

	if (fam != FamilySonos && fam != FamilyCast) || mode != ModeDirect || target == "" {
		return false
	}
	if pos+1 >= len(queue) {
		return false
	}

	var finished bool
	if fam == FamilySonos && r.sonos != nil {
		finished = r.sonos.TransportFinished(ctx, target)
	} else if fam == FamilyCast && r.cast != nil {
		finished = r.cast.TransportFinished(ctx, target)
	}
	if !finished {
		return false
	}

	nextIdx := pos + 1
	var nextPlayable *resolvedPlayable
	for nextIdx < len(queue) {
		p, err := r.resolvePlayable(ctx, queue[nextIdx])
		if err == nil {
			nextPlayable = p
			break
		}
		nextIdx++
	}

	if nextPlayable == nil {
		r.mu.Lock()
		if r.generation != gen {
			r.mu.Unlock()
			return false
		}
		r.queuePos = len(r.queue)
		r.activeTrackID = 0
		prevPinned := append([]string(nil), r.pinnedKeys...)
		r.pinnedKeys = nil
		r.mu.Unlock()
		if r.tokens != nil {
			r.tokens.RevokeTarget(target)
		}
		r.unpinKeys(prevPinned)
		r.publishState(r.GetState())
		return false
	}

	if r.tokens != nil {
		r.tokens.RevokeTarget(target)
	}
	minted, err := r.tokens.Mint(target, stream.KindTrack, strconv.FormatInt(nextPlayable.track.ID, 10), nextPlayable.servedExt)
	if err != nil {
		return false
	}
	streamURI := fmt.Sprintf("%s/stream/track/%s/%s.%s", r.streamBaseURL, minted.Token, url.PathEscape(strconv.FormatInt(nextPlayable.track.ID, 10)), url.PathEscape(nextPlayable.servedExt))

	if err := r.playOnHardware(ctx, fam, target, streamURI, nextPlayable.mime, nextPlayable.title, false); err != nil {
		r.tokens.Revoke(minted.Token)
		return false
	}

	r.mu.Lock()
	if r.generation != gen {
		r.mu.Unlock()
		r.tokens.Revoke(minted.Token)
		r.stopHardwareAsync(fam, target, true)
		return false
	}
	prevPinned := append([]string(nil), r.pinnedKeys...)
	r.queuePos = nextIdx
	r.activeTrackID = nextPlayable.track.ID
	r.pinnedKeys = []string{nextPlayable.cacheKey}
	r.mu.Unlock()

	r.unpinKeys(prevPinned)
	if r.cache != nil {
		r.cache.Pin(nextPlayable.cacheKey)
	}
	r.prewarmNext(queue, nextIdx)
	r.publishState(r.GetState())
	return true
}

// StartPoller starts the background Path A queue + hardware refresh poller.
func (r *OutputRouter) StartPoller() {
	r.pollerMu.Lock()
	defer r.pollerMu.Unlock()
	if r.pollerStop != nil {
		return
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	r.pollerStop = stopCh
	r.pollerDone = doneCh

	go func() {
		defer close(doneCh)
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			if r.sonos != nil && r.sonos.Available() {
				_, _ = r.sonos.Refresh(ctx, false)
			}
			if r.cast != nil && r.cast.Available() {
				_, _ = r.cast.Refresh(ctx, false)
			}
			r.AdvanceAutoQueue(ctx)
			cancel()

			interval := 15 * time.Second
			r.mu.Lock()
			if r.activeFamily != FamilyBrowser {
				interval = 5 * time.Second
			}
			r.mu.Unlock()

			timer := time.NewTimer(interval)
			select {
			case <-stopCh:
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}

// StopPoller stops the background poller and waits briefly for exit.
func (r *OutputRouter) StopPoller() {
	r.pollerMu.Lock()
	stopCh := r.pollerStop
	doneCh := r.pollerDone
	r.pollerStop = nil
	r.pollerDone = nil
	r.pollerMu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(2 * time.Second):
		}
	}
}

func (r *OutputRouter) playOnHardware(ctx context.Context, fam, targetID, uri, mime, title string, isRadio bool) error {
	switch fam {
	case FamilySonos:
		if r.sonos == nil {
			return ErrSonosUnavailable
		}
		return r.sonos.PlayURI(ctx, targetID, uri, title, isRadio)
	case FamilyCast:
		if r.cast == nil {
			return ErrCastUnavailable
		}
		return r.cast.PlayURI(ctx, targetID, uri, mime, title)
	default:
		return ErrInvalidOutputFamily
	}
}

func (r *OutputRouter) stopHardware(ctx context.Context, fam, targetID string, force bool) {
	switch fam {
	case FamilySonos:
		if r.sonos != nil {
			_, _ = r.sonos.Stop(ctx, targetID, force)
		}
	case FamilyCast:
		if r.cast != nil {
			_ = r.cast.Stop(ctx, targetID, force)
		}
	}
}

func (r *OutputRouter) stopHardwareAsync(fam, targetID string, force bool) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		r.stopHardware(ctx, fam, targetID, force)
	}()
}

func (r *OutputRouter) unpinKeys(keys []string) {
	if r.cache == nil {
		return
	}
	for _, k := range keys {
		r.cache.Unpin(k)
	}
}

func (r *OutputRouter) prewarmNext(queue []int64, pos int) {
	if r.provider == nil || pos+1 >= len(queue) {
		return
	}
	nextID := queue[pos+1]
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if p, err := r.resolvePlayable(ctx, nextID); err == nil {
			_, _ = r.provider.Resolve(ctx, p.track, p.servedExt == "mp3" && !strings.EqualFold(p.track.Format, "mp3"))
		}
	}()
}

func (r *OutputRouter) publishState(state RouterState) {
	if r.eventBus != nil {
		r.eventBus.Publish("outputs", state)
	}
}
