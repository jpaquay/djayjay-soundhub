package stream

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const (
	prerollRingBytes  = 16384 // 16 KiB pre-roll ring buffer
	maxChunkBytes     = 65536 // 64 KiB max PCM chunk size
	underrunFrameMs   = 40
	maxUnderrunStall  = 10 * time.Second
	listenerQueueSize = 64
)

var (
	ErrUnknownSession = errors.New("relay: unknown or inactive session")
	ErrStaleSeq       = errors.New("relay: stale chunk sequence")
	ErrChunkTooLarge  = errors.New("relay: chunk exceeds max size")
	ErrRelayBusy      = errors.New("relay: ffmpeg session busy")
	ErrInvalidFormat  = errors.New("relay: invalid PCM format")
)

// RelayProcess abstracts an FFmpeg subprocess (or mock pipe) for unit testing.
type RelayProcess interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	Wait() error
	Kill() error
}

// ProcessFactory launches the encoder process for a given argv.
type ProcessFactory func(argv []string) (RelayProcess, error)

// RelayConfig configures RelayManager.
type RelayConfig struct {
	FFmpegBin      string
	BitrateKbps    int
	IdleTimeout    time.Duration
	PrerollWait    time.Duration
	ProcessFactory ProcessFactory
}

// RelaySessionInfo is returned by RelayManager.Start.
type RelaySessionInfo struct {
	SessionID     string `json:"session_id"`
	Token         string `json:"token,omitempty"`
	StreamURLPath string `json:"stream_url_path,omitempty"`
	BitrateKbps   int    `json:"bitrate_kbps"`
	SampleRate    int    `json:"sample_rate"`
}

// RelayStatus reports live relay telemetry.
type RelayStatus struct {
	Active         bool    `json:"active"`
	SessionID      string  `json:"session_id,omitempty"`
	TargetID       string  `json:"target_id,omitempty"`
	SampleRate     int     `json:"sample_rate,omitempty"`
	BitrateKbps    int     `json:"bitrate_kbps"`
	Listeners      int     `json:"listeners"`
	ChunksIn       uint64  `json:"chunks_in"`
	BytesIn        uint64  `json:"bytes_in"`
	UnderrunFrames uint64  `json:"underrun_frames"`
	DroppedChunks  uint64  `json:"dropped_chunks"`
	UptimeSec      float64 `json:"uptime_s"`
}

type osRelayProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
}

func (p *osRelayProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *osRelayProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *osRelayProcess) Wait() error           { return p.cmd.Wait() }
func (p *osRelayProcess) Kill() error {
	if p.cmd.Process != nil {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
		time.Sleep(50 * time.Millisecond)
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		return p.cmd.Process.Kill()
	}
	return nil
}

// DefaultFFmpegArgs builds the hardened CBR MP3 ICY relay command arguments.
func DefaultFFmpegArgs(ffmpegBin string, sampleRate, channels int, format string, bitrateKbps int) []string {
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	args := []string{
		ffmpegBin,
		"-nostdin",
		"-hide_banner",
		"-loglevel", "error",
		"-protocol_whitelist", "pipe,file",
		"-max_alloc", "134217728",
		"-threads", "1",
		"-f", format,
		"-ar", strconv.Itoa(sampleRate),
		"-ac", strconv.Itoa(channels),
		"-i", "pipe:0",
		"-c:a", "libmp3lame",
		"-b:a", fmt.Sprintf("%dk", bitrateKbps),
		"-minrate", fmt.Sprintf("%dk", bitrateKbps),
		"-maxrate", fmt.Sprintf("%dk", bitrateKbps),
		"-bufsize", fmt.Sprintf("%dk", bitrateKbps*2),
	}
	if sampleRate > 48000 {
		// Standard MP3 / Sonos S1 / Chromecast cap at 48 kHz; resample 88.2/96 kHz studio interfaces cleanly.
		args = append(args, "-ar", "44100")
	}
	args = append(args,
		"-write_xing", "0",
		"-flush_packets", "1",
		"-f", "mp3",
		"pipe:1",
	)
	return args
}

func defaultProcessFactory(argv []string) (RelayProcess, error) {
	if len(argv) == 0 {
		return nil, errors.New("relay: empty ffmpeg argv")
	}
	bin, err := exec.LookPath(argv[0])
	if err != nil {
		return nil, fmt.Errorf("relay: ffmpeg not found: %w", err)
	}
	cmd := exec.Command(bin, argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	return &osRelayProcess{cmd: cmd, stdin: stdin, stdout: stdout}, nil
}

type relaySession struct {
	id          string
	token       string
	targetID    string
	sampleRate  int
	bitrateKbps int
	proc        RelayProcess
	startedAt   time.Time

	mu             sync.Mutex
	active         bool
	hasSeq         bool
	lastSeq        int64
	firstChunkSeen bool
	lastChunkAt    time.Time
	chunksIn       uint64
	bytesIn        uint64
	underrunFrames uint64
	droppedChunks  uint64

	jitterCh     chan []byte
	stopCh       chan struct{}
	stopOnce     sync.Once
	doneCh       chan struct{}
	silenceFrame []byte

	ringMu    sync.Mutex
	ring      [][]byte
	ringBytes int
	listeners map[chan []byte]struct{}
}

// RelayManager supervises a single Semaphore(1) hardened FFmpeg live PCM->MP3 ICY session.
type RelayManager struct {
	tokens      *TokenStore
	cfg         RelayConfig
	ffmpegSem   chan struct{}
	mu          sync.Mutex
	session     *relaySession
	semAcquired bool
}

// NewRelayManager creates a RelayManager bound to tokens.
func NewRelayManager(tokens *TokenStore, cfg RelayConfig) *RelayManager {
	if cfg.BitrateKbps <= 0 {
		cfg.BitrateKbps = 192
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 30 * time.Second
	}
	if cfg.PrerollWait <= 0 {
		cfg.PrerollWait = 160 * time.Millisecond
	}
	if cfg.FFmpegBin == "" {
		cfg.FFmpegBin = "ffmpeg"
	}
	if cfg.ProcessFactory == nil {
		cfg.ProcessFactory = defaultProcessFactory
	}
	return &RelayManager{
		tokens:    tokens,
		cfg:       cfg,
		ffmpegSem: make(chan struct{}, 1),
	}
}

func isSupportedRelaySampleRate(sr int) bool {
	switch sr {
	case 16000, 22050, 24000, 32000, 44100, 48000, 88200, 96000:
		return true
	default:
		return false
	}
}

// Start stops any prior session and starts a new live s16le PCM->MP3 relay session.
func (m *RelayManager) Start(ctx context.Context, sampleRate, channels int, format, targetID string) (*RelaySessionInfo, error) {
	if !isSupportedRelaySampleRate(sampleRate) {
		return nil, fmt.Errorf("%w: unsupported sample rate %d", ErrInvalidFormat, sampleRate)
	}
	if channels != 2 {
		return nil, fmt.Errorf("%w: unsupported channels %d", ErrInvalidFormat, channels)
	}
	if format != "s16le" {
		return nil, fmt.Errorf("%w: unsupported format %q", ErrInvalidFormat, format)
	}

	_ = m.Stop("")

	select {
	case m.ffmpegSem <- struct{}{}:
	case <-time.After(5 * time.Second):
		return nil, ErrRelayBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	var sidRaw [12]byte
	if _, err := rand.Read(sidRaw[:]); err != nil {
		<-m.ffmpegSem
		return nil, err
	}
	sid := hex.EncodeToString(sidRaw[:])

	var tok string
	var streamPath string
	if m.tokens != nil {
		minted, err := m.tokens.Mint(targetID, KindLive, KindLive, "mp3")
		if err != nil {
			<-m.ffmpegSem
			return nil, err
		}
		tok = minted.Token
		streamPath = "/stream/live/" + tok + ".mp3"
	}

	argv := DefaultFFmpegArgs(m.cfg.FFmpegBin, sampleRate, channels, format, m.cfg.BitrateKbps)
	proc, err := m.cfg.ProcessFactory(argv)
	if err != nil {
		if m.tokens != nil && tok != "" {
			m.tokens.Revoke(tok)
		}
		<-m.ffmpegSem
		return nil, err
	}

	now := time.Now()
	silenceBytes := (sampleRate * underrunFrameMs / 1000) * 4 // 16-bit stereo = 4 bytes/frame
	sess := &relaySession{
		id:           sid,
		token:        tok,
		targetID:     targetID,
		sampleRate:   sampleRate,
		bitrateKbps:  m.cfg.BitrateKbps,
		proc:         proc,
		startedAt:    now,
		active:       true,
		lastChunkAt:  now,
		jitterCh:     make(chan []byte, 32),
		stopCh:       make(chan struct{}),
		doneCh:       make(chan struct{}),
		silenceFrame: make([]byte, silenceBytes),
		listeners:    make(map[chan []byte]struct{}),
	}

	m.mu.Lock()
	m.session = sess
	m.semAcquired = true
	m.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		m.feederLoop(sess)
	}()
	go func() {
		defer wg.Done()
		m.readerLoop(sess)
	}()
	if m.cfg.IdleTimeout > 0 {
		go m.watchdogLoop(sess)
	}
	go func() {
		wg.Wait()
		close(sess.doneCh)
	}()

	return &RelaySessionInfo{
		SessionID:     sid,
		Token:         tok,
		StreamURLPath: streamPath,
		BitrateKbps:   m.cfg.BitrateKbps,
		SampleRate:    sampleRate,
	}, nil
}

// PushChunk validates chunk size, session ID, and monotonic seq, returning typed sentinel errors.
func (m *RelayManager) PushChunk(sid string, seq int64, pcm []byte) error {
	if len(pcm) > maxChunkBytes {
		return ErrChunkTooLarge
	}

	m.mu.Lock()
	sess := m.session
	m.mu.Unlock()

	if sess == nil || sid == "" || sess.id != sid {
		return ErrUnknownSession
	}

	sess.mu.Lock()
	if !sess.active {
		sess.mu.Unlock()
		return ErrUnknownSession
	}
	if sess.hasSeq && seq <= sess.lastSeq {
		sess.mu.Unlock()
		return ErrStaleSeq
	}
	sess.hasSeq = true
	sess.lastSeq = seq
	sess.firstChunkSeen = true
	sess.lastChunkAt = time.Now()
	sess.chunksIn++
	sess.bytesIn += uint64(len(pcm))
	tok := sess.token
	sess.mu.Unlock()

	if m.tokens != nil && tok != "" {
		m.tokens.Touch(tok)
	}

	cp := make([]byte, len(pcm))
	copy(cp, pcm)

	select {
	case sess.jitterCh <- cp:
	default:
		select {
		case <-sess.jitterCh:
			sess.mu.Lock()
			sess.droppedChunks++
			sess.mu.Unlock()
		default:
		}
		select {
		case sess.jitterCh <- cp:
		default:
			sess.mu.Lock()
			sess.droppedChunks++
			sess.mu.Unlock()
		}
	}
	return nil
}

func (m *RelayManager) feederLoop(sess *relaySession) {
	stdin := sess.proc.Stdin()
	if stdin == nil {
		return
	}
	defer func() { _ = stdin.Close() }()

	if m.cfg.PrerollWait > 0 {
		deadline := time.NewTimer(m.cfg.PrerollWait)
		tick := time.NewTicker(10 * time.Millisecond)
		for {
			sess.mu.Lock()
			seen := sess.firstChunkSeen
			sess.mu.Unlock()
			if seen {
				break
			}
			select {
			case <-sess.stopCh:
				deadline.Stop()
				tick.Stop()
				return
			case <-deadline.C:
				goto feedLoop
			case <-tick.C:
			}
		}
	feedLoop:
		deadline.Stop()
		tick.Stop()
	}

	frameTimer := time.NewTimer(underrunFrameMs * time.Millisecond)
	defer frameTimer.Stop()

	for {
		if !frameTimer.Stop() {
			select {
			case <-frameTimer.C:
			default:
			}
		}
		frameTimer.Reset(underrunFrameMs * time.Millisecond)

		select {
		case <-sess.stopCh:
			return
		case chunk := <-sess.jitterCh:
			if len(chunk) > 0 {
				if _, err := stdin.Write(chunk); err != nil {
					return
				}
			}
		case <-frameTimer.C:
			sess.mu.Lock()
			stall := time.Since(sess.lastChunkAt)
			sess.mu.Unlock()
			if stall < maxUnderrunStall && len(sess.silenceFrame) > 0 {
				if _, err := stdin.Write(sess.silenceFrame); err != nil {
					return
				}
				sess.mu.Lock()
				sess.underrunFrames++
				sess.mu.Unlock()
			}
		}
	}
}

func (m *RelayManager) readerLoop(sess *relaySession) {
	stdout := sess.proc.Stdout()
	if stdout == nil {
		_ = m.Stop(sess.id)
		return
	}
	buf := make([]byte, 4096)
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			m.fanoutChunk(sess, chunk)
		}
		if err != nil {
			break
		}
	}
	_ = m.Stop(sess.id)
}

func (m *RelayManager) fanoutChunk(sess *relaySession, chunk []byte) {
	sess.ringMu.Lock()
	defer sess.ringMu.Unlock()

	sess.ring = append(sess.ring, chunk)
	sess.ringBytes += len(chunk)
	for sess.ringBytes > prerollRingBytes && len(sess.ring) > 1 {
		evicted := sess.ring[0]
		sess.ring = sess.ring[1:]
		sess.ringBytes -= len(evicted)
	}

	for ch := range sess.listeners {
		select {
		case ch <- chunk:
		default:
			select {
			case <-ch:
			default:
			}
			sess.mu.Lock()
			sess.droppedChunks++
			sess.mu.Unlock()
			select {
			case ch <- chunk:
			default:
			}
		}
	}
}

func (m *RelayManager) watchdogLoop(sess *relaySession) {
	interval := m.cfg.IdleTimeout / 4
	if interval > time.Second {
		interval = time.Second
	}
	if interval < 25*time.Millisecond {
		interval = 25 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-sess.stopCh:
			return
		case <-ticker.C:
			sess.mu.Lock()
			idle := time.Since(sess.lastChunkAt)
			sess.mu.Unlock()
			if idle >= m.cfg.IdleTimeout {
				_ = m.Stop(sess.id)
				return
			}
		}
	}
}

// Subscribe attaches a stream listener to the active session matching token,
// returning a snapshot of the 16 KiB ring pre-roll, a live chunk channel, and an unsubscribe func.
func (m *RelayManager) Subscribe(token string) (preroll [][]byte, ch <-chan []byte, unsubscribe func(), ok bool) {
	m.mu.Lock()
	sess := m.session
	m.mu.Unlock()

	if sess == nil || token == "" || sess.token != token {
		return nil, nil, nil, false
	}
	sess.mu.Lock()
	active := sess.active
	sess.mu.Unlock()
	if !active {
		return nil, nil, nil, false
	}

	lq := make(chan []byte, listenerQueueSize)
	sess.ringMu.Lock()
	sess.mu.Lock()
	stillActive := sess.active
	sess.mu.Unlock()
	if !stillActive {
		sess.ringMu.Unlock()
		return nil, nil, nil, false
	}
	snap := make([][]byte, len(sess.ring))
	copy(snap, sess.ring)
	sess.listeners[lq] = struct{}{}
	sess.ringMu.Unlock()

	unsub := func() {
		sess.ringMu.Lock()
		if _, exists := sess.listeners[lq]; exists {
			delete(sess.listeners, lq)
			close(lq)
		}
		sess.ringMu.Unlock()
	}
	return snap, lq, unsub, true
}

// Stop terminates the active relay session (or only if sid matches when sid != "").
func (m *RelayManager) Stop(sid string) error {
	m.mu.Lock()
	sess := m.session
	if sess == nil {
		m.mu.Unlock()
		return nil
	}
	if sid != "" && sess.id != sid {
		m.mu.Unlock()
		return ErrUnknownSession
	}
	m.session = nil
	releaseSem := m.semAcquired
	m.semAcquired = false
	m.mu.Unlock()

	sess.mu.Lock()
	sess.active = false
	sess.mu.Unlock()

	sess.stopOnce.Do(func() {
		close(sess.stopCh)
	})

	if sess.proc != nil {
		if stdin := sess.proc.Stdin(); stdin != nil {
			_ = stdin.Close()
		}
		_ = sess.proc.Kill()
		if stdout := sess.proc.Stdout(); stdout != nil {
			_ = stdout.Close()
		}
		waitDone := make(chan struct{})
		go func() {
			_ = sess.proc.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
		case <-time.After(1500 * time.Millisecond):
		}
	}

	sess.ringMu.Lock()
	for ch := range sess.listeners {
		delete(sess.listeners, ch)
		close(ch)
	}
	sess.ringMu.Unlock()

	if m.tokens != nil && sess.token != "" {
		m.tokens.Revoke(sess.token)
	}
	if releaseSem {
		<-m.ffmpegSem
	}
	return nil
}

// CloseAll shuts down any active relay session cleanly.
func (m *RelayManager) CloseAll() {
	_ = m.Stop("")
}

// Status returns telemetry for the current relay session.
func (m *RelayManager) Status() RelayStatus {
	m.mu.Lock()
	sess := m.session
	m.mu.Unlock()

	if sess == nil {
		return RelayStatus{
			Active:      false,
			BitrateKbps: m.cfg.BitrateKbps,
		}
	}

	sess.mu.Lock()
	active := sess.active
	chunksIn := sess.chunksIn
	bytesIn := sess.bytesIn
	underrun := sess.underrunFrames
	dropped := sess.droppedChunks
	sess.mu.Unlock()

	if !active {
		return RelayStatus{
			Active:      false,
			BitrateKbps: m.cfg.BitrateKbps,
		}
	}

	sess.ringMu.Lock()
	listeners := len(sess.listeners)
	sess.ringMu.Unlock()

	return RelayStatus{
		Active:         true,
		SessionID:      sess.id,
		TargetID:       sess.targetID,
		SampleRate:     sess.sampleRate,
		BitrateKbps:    sess.bitrateKbps,
		Listeners:      listeners,
		ChunksIn:       chunksIn,
		BytesIn:        bytesIn,
		UnderrunFrames: underrun,
		DroppedChunks:  dropped,
		UptimeSec:      time.Since(sess.startedAt).Seconds(),
	}
}
