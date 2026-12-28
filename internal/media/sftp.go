package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/security"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/sync/singleflight"
)

const (
	maxSFTPFileBytes  int64 = 512 << 20 // 512 MiB cap per track fetch
	maxSSHStderrBytes       = 2048
)

// SSHStreamOpener abstracts opening remote audio files over SSH/SFTP for production
// pooling and deterministic unit testing.
type SSHStreamOpener interface {
	OpenRemoteFile(ctx context.Context, absRemotePath string) (io.ReadCloser, error)
	Close() error
}

// SFTPConfig configures a pure-Go SSH/SFTP media provider backed by an LRUCache.
type SFTPConfig struct {
	Host           string
	Port           int
	User           string
	Root           string
	KeyFile        string
	KnownHostsFile string
	Cache          *LRUCache
	FFmpegBin      string
	DisableFFmpeg  bool
	Opener         SSHStreamOpener

	// allowLoopbackForTest permits loopback SSH servers in unit tests only.
	allowLoopbackForTest bool
}

// SFTPProvider fetches remote NAS audio files over pure-Go SSH into an LRUCache with
// strict path containment, fail-closed known_hosts verification, and singleflight
// deduplication so concurrent HTTP Range requests transfer each file at most once.
type SFTPProvider struct {
	host         string
	port         int
	user         string
	root         string
	opener       SSHStreamOpener
	cache        *LRUCache
	ffmpegBin    string
	niceBin      string
	fetchSem     chan struct{}
	transcodeSem chan struct{}
	sf           singleflight.Group
	ready        bool
}

// NewSFTPProvider initializes an SFTPProvider. When key/known_hosts files are not
// mounted yet, ready remains false so startup stays non-fatal and Capabilities().SFTP
// accurately reports false.
func NewSFTPProvider(cfg SFTPConfig) (*SFTPProvider, error) {
	if cfg.Cache == nil {
		return nil, errors.New("media: SFTPProvider requires a non-nil LRUCache")
	}

	root := strings.TrimSpace(cfg.Root)
	if root == "" {
		root = "/music"
	}
	root = path.Clean(root)
	if !strings.HasPrefix(root, "/") {
		return nil, fmt.Errorf("media: invalid SFTP root %q: must be absolute POSIX path", cfg.Root)
	}

	port := cfg.Port
	if port <= 0 {
		port = 22
	}

	ffmpegBin, niceBin := resolveFFmpegBins(cfg.DisableFFmpeg, cfg.FFmpegBin)
	p := &SFTPProvider{
		host:         strings.TrimSpace(cfg.Host),
		port:         port,
		user:         strings.TrimSpace(cfg.User),
		root:         root,
		cache:        cfg.Cache,
		ffmpegBin:    ffmpegBin,
		niceBin:      niceBin,
		fetchSem:     make(chan struct{}, 3),
		transcodeSem: make(chan struct{}, 2),
	}

	if cfg.Opener != nil {
		p.opener = cfg.Opener
		p.ready = p.host != ""
		return p, nil
	}

	keyPath := strings.TrimSpace(cfg.KeyFile)
	khPath := strings.TrimSpace(cfg.KnownHostsFile)
	if p.host == "" || p.user == "" || keyPath == "" || khPath == "" {
		return p, nil
	}
	if _, err := os.Stat(keyPath); err != nil {
		return p, nil
	}
	if _, err := os.Stat(khPath); err != nil {
		return p, nil
	}

	opener, err := newSSHExecOpener(
		p.host,
		p.port,
		p.user,
		keyPath,
		khPath,
		cfg.allowLoopbackForTest,
	)
	if err != nil {
		return nil, err
	}
	p.opener = opener
	p.ready = true
	return p, nil
}

func (p *SFTPProvider) Name() string {
	return "sftp"
}

func (p *SFTPProvider) Capabilities() ProviderCaps {
	return ProviderCaps{
		SFTP:      p != nil && p.ready && p.opener != nil,
		Transcode: p != nil && p.ffmpegBin != "",
	}
}

func (p *SFTPProvider) Close() error {
	if p == nil || p.opener == nil {
		return nil
	}
	return p.opener.Close()
}

func (p *SFTPProvider) remotePath(relPath string) (safeRel, absRemote string, err error) {
	safeRel, err = security.SafeRelPath(relPath)
	if err != nil {
		return "", "", ErrNotFound
	}
	rootPrefix := p.root
	if rootPrefix != "/" {
		rootPrefix += "/"
	}
	joined := path.Clean(rootPrefix + safeRel)
	if !strings.HasPrefix(joined, rootPrefix) || joined == p.root {
		return "", "", ErrNotFound
	}
	return safeRel, joined, nil
}

func (p *SFTPProvider) Resolve(ctx context.Context, track catalog.Track, transcode bool) (*MediaObject, error) {
	if err := CheckTrackPlayable(track); err != nil {
		return nil, err
	}
	if !p.ready || p.opener == nil {
		return nil, ErrNotFound
	}

	safeRel, absRemote, err := p.remotePath(track.Path)
	if err != nil {
		return nil, err
	}

	rawFmt := resolveTrackFormat(track, safeRel)
	if rawFmt == "m4p" {
		return nil, ErrDRMBlocked
	}
	needsTranscode := trackNeedsTranscode(track, rawFmt, transcode)
	if needsTranscode && p.ffmpegBin == "" {
		return nil, ErrTranscodeUnavailable
	}

	outExt := rawFmt
	if needsTranscode {
		outExt = "mp3"
	}
	if outExt == "" {
		return nil, ErrUnsupported
	}

	sigInput := fmt.Sprintf("%s:%d|%s|%d|%d", p.host, p.port, absRemote, track.MtimeUnix, track.FileSize)
	rawSum := sha256.Sum256([]byte(sigInput))
	keyHex := hex.EncodeToString(rawSum[:12])
	rawKey := fmt.Sprintf("sftp_%s.%s", keyHex, rawFmt)
	servedKey := rawKey
	if needsTranscode {
		servedKey = fmt.Sprintf("sftptx_%s.mp3", keyHex)
	}

	if _, sz, modTime, ok := p.cache.Get(servedKey); ok {
		return p.cachedMediaObject(servedKey, outExt, sz, modTime), nil
	}

	_, err, _ = p.sf.Do(servedKey, func() (any, error) {
		if _, sz, _, ok := p.cache.Get(servedKey); ok {
			return sz, nil
		}
		if !needsTranscode {
			return p.fetchIntoCache(ctx, rawKey, absRemote)
		}

		if _, _, _, ok := p.cache.Get(rawKey); !ok {
			if _, innerErr, _ := p.sf.Do(rawKey, func() (any, error) {
				if _, sz, _, ok := p.cache.Get(rawKey); ok {
					return sz, nil
				}
				return p.fetchIntoCache(ctx, rawKey, absRemote)
			}); innerErr != nil {
				return nil, innerErr
			}
		}

		rawPath, _, _, ok := p.cache.Get(rawKey)
		if !ok {
			return nil, ErrNotFound
		}
		_, sz, putErr := p.cache.PutFromWriter(servedKey, func(w io.Writer) error {
			return p.runFFmpegToWriter(ctx, rawPath, w)
		})
		return sz, putErr
	})
	if err != nil {
		return nil, err
	}

	_, sz, modTime, ok := p.cache.Get(servedKey)
	if !ok {
		return nil, ErrNotFound
	}
	return p.cachedMediaObject(servedKey, outExt, sz, modTime), nil
}

func (p *SFTPProvider) fetchIntoCache(ctx context.Context, cacheKey, absRemote string) (int64, error) {
	select {
	case p.fetchSem <- struct{}{}:
		defer func() { <-p.fetchSem }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}

	rc, err := p.opener.OpenRemoteFile(ctx, absRemote)
	if err != nil {
		return 0, err
	}
	defer rc.Close()

	_, sz, err := p.cache.Put(cacheKey, rc)
	if err != nil {
		return 0, err
	}
	return sz, nil
}

func (p *SFTPProvider) cachedMediaObject(cacheKey, ext string, size int64, modTime time.Time) *MediaObject {
	etag := fmt.Sprintf("\"%x-%x\"", modTime.UnixNano(), size)
	return &MediaObject{
		Path:        cacheKey,
		ContentType: ContentTypeForExt(ext),
		Ext:         ext,
		Size:        size,
		ModTime:     modTime,
		ETag:        etag,
		Open: func(_ context.Context) (io.ReadSeekCloser, error) {
			f, _, err := p.cache.Open(cacheKey)
			return f, err
		},
	}
}

func (p *SFTPProvider) runFFmpegToWriter(ctx context.Context, srcPath string, w io.Writer) error {
	select {
	case p.transcodeSem <- struct{}{}:
		defer func() { <-p.transcodeSem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	args := []string{
		"-nostdin",
		"-hide_banner",
		"-loglevel", "error",
		"-protocol_whitelist", "file,pipe",
		"-max_alloc", "134217728",
		"-threads", "1",
		"-i", srcPath,
		"-vn",
		"-c:a", "libmp3lame",
		"-b:a", "192k",
		"-f", "mp3",
		"pipe:1",
	}
	var cmd *exec.Cmd
	if p.niceBin != "" {
		niceArgs := append([]string{"-n", "10", p.ffmpegBin}, args...)
		cmd = exec.CommandContext(ctx, p.niceBin, niceArgs...)
	} else {
		cmd = exec.CommandContext(ctx, p.ffmpegBin, args...)
	}
	cmd.Stdout = w
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("media: sftp ffmpeg transcode failed: %w (%s)", err, strings.TrimSpace(errBuf.String()))
	}
	return nil
}

// ReadArt returns ErrNotFound; remote artwork is not fetched synchronously on demand.
func (p *SFTPProvider) ReadArt(_ context.Context, _ string) ([]byte, string, error) {
	return nil, "", ErrNotFound
}

type sshExecOpener struct {
	addr          string
	user          string
	signer        ssh.Signer
	hostKeyCB     ssh.HostKeyCallback
	hostKeyAlgos  []string
	allowLoopback bool

	mu     sync.Mutex
	client *ssh.Client
}

func knownHostKeyAlgorithms(knownHostsFile, addr string) []string {
	raw, err := os.ReadFile(knownHostsFile)
	if err != nil {
		return nil
	}
	target := knownhosts.Normalize(addr)
	seenTypes := make(map[string]bool)
	rest := raw
	for len(rest) > 0 {
		marker, hosts, pubKey, _, next, perr := ssh.ParseKnownHosts(rest)
		if perr != nil {
			if errors.Is(perr, io.EOF) {
				break
			}
			idx := bytes.IndexByte(rest, '\n')
			if idx < 0 {
				break
			}
			rest = rest[idx+1:]
			continue
		}
		rest = next
		if marker == "revoked" || pubKey == nil {
			continue
		}
		matched := false
		for _, h := range hosts {
			if knownhosts.Normalize(h) == target {
				matched = true
				break
			}
		}
		if matched {
			seenTypes[pubKey.Type()] = true
		}
	}
	if len(seenTypes) == 0 {
		return nil
	}
	var algos []string
	added := make(map[string]bool)
	addAlgo := func(a string) {
		if !added[a] {
			added[a] = true
			algos = append(algos, a)
		}
	}
	if seenTypes[ssh.KeyAlgoED25519] {
		addAlgo(ssh.KeyAlgoED25519)
		delete(seenTypes, ssh.KeyAlgoED25519)
	}
	if seenTypes[ssh.KeyAlgoRSA] {
		addAlgo(ssh.KeyAlgoRSASHA512)
		addAlgo(ssh.KeyAlgoRSASHA256)
		addAlgo(ssh.KeyAlgoRSA)
		delete(seenTypes, ssh.KeyAlgoRSA)
	}
	for kt := range seenTypes {
		addAlgo(kt)
	}
	return algos
}

func newSSHExecOpener(host string, port int, user, keyFile, knownHostsFile string, allowLoopback bool) (*sshExecOpener, error) {
	keyPEM, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("media: read ssh private key: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("media: parse ssh private key: %w", err)
	}
	hostKeyCB, err := knownhosts.New(knownHostsFile)
	if err != nil {
		return nil, fmt.Errorf("media: load ssh known_hosts: %w", err)
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))

	return &sshExecOpener{
		addr:          addr,
		user:          user,
		signer:        signer,
		hostKeyCB:     hostKeyCB,
		hostKeyAlgos:  knownHostKeyAlgorithms(knownHostsFile, addr),
		allowLoopback: allowLoopback,
	}, nil
}

func (o *sshExecOpener) getClient(ctx context.Context) (*ssh.Client, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.client != nil {
		return o.client, nil
	}
	return o.dialLocked(ctx)
}

func (o *sshExecOpener) resetAndDial(ctx context.Context, stale *ssh.Client) (*ssh.Client, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.client != nil && o.client == stale {
		_ = o.client.Close()
		o.client = nil
	}
	if o.client != nil {
		return o.client, nil
	}
	return o.dialLocked(ctx)
}

func (o *sshExecOpener) dialLocked(ctx context.Context) (*ssh.Client, error) {
	var dialer *net.Dialer
	if o.allowLoopback {
		dialer = &net.Dialer{Timeout: 10 * time.Second}
	} else {
		dialer = security.SafeOutboundDialer(true)
	}

	conn, err := dialer.DialContext(ctx, "tcp", o.addr)
	if err != nil {
		return nil, fmt.Errorf("media: ssh dial %s: %w", o.addr, err)
	}
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

	sshCfg := &ssh.ClientConfig{
		User:              o.user,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(o.signer)},
		HostKeyCallback:   o.hostKeyCB,
		HostKeyAlgorithms: o.hostKeyAlgos,
		Timeout:           10 * time.Second,
	}
	cc, chans, reqs, err := ssh.NewClientConn(conn, o.addr, sshCfg)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("media: ssh handshake %s: %w", o.addr, err)
	}
	_ = conn.SetDeadline(time.Time{})

	client := ssh.NewClient(cc, chans, reqs)
	o.client = client
	return client, nil
}

func (o *sshExecOpener) OpenRemoteFile(ctx context.Context, absRemotePath string) (io.ReadCloser, error) {
	if !isSafeAbsPOSIXPath(absRemotePath) {
		return nil, ErrNotFound
	}

	client, err := o.getClient(ctx)
	if err != nil {
		return nil, err
	}
	sess, err := client.NewSession()
	if err != nil {
		client, err = o.resetAndDial(ctx, client)
		if err != nil {
			return nil, err
		}
		sess, err = client.NewSession()
		if err != nil {
			return nil, fmt.Errorf("media: ssh session: %w", err)
		}
	}

	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("media: ssh stdout pipe: %w", err)
	}
	errBuf := &cappedBuffer{max: maxSSHStderrBytes}
	sess.Stderr = errBuf

	cmd := "cat -- " + shellSingleQuotePOSIX(absRemotePath)
	if err := sess.Start(cmd); err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("media: ssh exec cat: %w", err)
	}

	stopCancel := context.AfterFunc(ctx, func() {
		_ = sess.Close()
	})
	return &sshStreamReader{
		sess:       sess,
		stdout:     stdout,
		errBuf:     errBuf,
		stopCancel: stopCancel,
	}, nil
}

func (o *sshExecOpener) Close() error {
	o.mu.Lock()
	c := o.client
	o.client = nil
	o.mu.Unlock()
	if c != nil {
		return c.Close()
	}
	return nil
}

type sshStreamReader struct {
	sess       *ssh.Session
	stdout     io.Reader
	errBuf     *cappedBuffer
	stopCancel func() bool
	readBytes  int64
	eofErr     error
	waited     bool
	closed     bool
}

func (r *sshStreamReader) Read(p []byte) (int, error) {
	if r.eofErr != nil {
		return 0, r.eofErr
	}
	n, err := r.stdout.Read(p)
	r.readBytes += int64(n)
	if r.readBytes > maxSFTPFileBytes {
		r.eofErr = errors.New("media: remote audio exceeds 512 MiB cap")
		return n, r.eofErr
	}
	if err == io.EOF {
		if waitErr := r.waitOnce(); waitErr != nil {
			r.eofErr = waitErr
			return n, waitErr
		}
		r.eofErr = io.EOF
		return n, io.EOF
	}
	return n, err
}

func (r *sshStreamReader) waitOnce() error {
	if r.waited {
		return nil
	}
	r.waited = true
	if waitErr := r.sess.Wait(); waitErr != nil {
		msg := strings.ToLower(r.errBuf.String())
		if strings.Contains(msg, "no such file") {
			return ErrNotFound
		}
		return fmt.Errorf("media: remote stream error: %w (%s)", waitErr, strings.TrimSpace(r.errBuf.String()))
	}
	return nil
}

func (r *sshStreamReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	if r.stopCancel != nil {
		r.stopCancel()
	}
	return r.sess.Close()
}

type cappedBuffer struct {
	max int
	buf bytes.Buffer
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	if b.buf.Len() < b.max {
		rem := b.max - b.buf.Len()
		if len(p) > rem {
			p = p[:rem]
		}
		b.buf.Write(p)
	}
	return origLen, nil
}

func (b *cappedBuffer) String() string {
	return b.buf.String()
}

func isSafeAbsPOSIXPath(p string) bool {
	if !strings.HasPrefix(p, "/") || len(p) < 2 {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return false
		}
	}
	return true
}

func shellSingleQuotePOSIX(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
