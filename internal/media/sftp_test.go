package media

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"golang.org/x/crypto/ssh"
)

type mockSSHOpener struct {
	opens atomic.Int64
	files map[string][]byte
	delay time.Duration
}

func (m *mockSSHOpener) OpenRemoteFile(_ context.Context, absRemotePath string) (io.ReadCloser, error) {
	m.opens.Add(1)
	if m.delay > 0 {
		time.Sleep(m.delay)
	}
	data, ok := m.files[absRemotePath]
	if !ok {
		return nil, ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (m *mockSSHOpener) Close() error { return nil }

func TestSFTPProviderConfinementDRMSingleflightAndComposite(t *testing.T) {
	t.Parallel()
	cacheDir := t.TempDir()
	cache, err := NewLRUCache(cacheDir, 2<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cache.Close() }()

	payload := bytes.Repeat([]byte("SFTPAUDIO"), 512)
	mock := &mockSSHOpener{
		delay: 30 * time.Millisecond,
		files: map[string][]byte{
			"/volume1/music/House/Track One.mp3": payload,
		},
	}

	prov, err := NewSFTPProvider(SFTPConfig{
		Host:          "192.168.10.25",
		Port:          22,
		User:          "reader",
		Root:          "/volume1/music",
		Cache:         cache,
		DisableFFmpeg: true,
		Opener:        mock,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prov.Close() }()

	comp := NewCompositeProvider(nil, nil)
	comp.SetSFTP(prov)
	caps := comp.Capabilities()
	if !caps.SFTP || caps.Local || caps.GCS {
		t.Fatalf("unexpected composite capabilities: %+v", caps)
	}

	ctx := context.Background()

	// 1. Reject unsafe relative paths & DRM .m4p before dialing opener.
	for _, bad := range []string{"../etc/passwd", "/etc/passwd", "-flag.mp3", "House\\song.mp3"} {
		if _, err := comp.Resolve(ctx, catalog.Track{
			ID:             1,
			Path:           bad,
			Source:         "sftp",
			Format:         "mp3",
			PlayableReason: "native",
		}, false); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound for unsafe path %q, got %v", bad, err)
		}
	}
	if _, err := comp.Resolve(ctx, catalog.Track{
		ID:             2,
		Path:           "House/locked.m4p",
		Source:         "sftp",
		Format:         "m4p",
		PlayableReason: "drm_m4p",
	}, false); !errors.Is(err, ErrDRMBlocked) {
		t.Fatalf("expected ErrDRMBlocked for m4p, got %v", err)
	}
	if got := mock.opens.Load(); got != 0 {
		t.Fatalf("expected 0 opener calls on rejected paths, got %d", got)
	}

	// 2. Concurrent resolves share a single SFTP transfer via singleflight.
	track := catalog.Track{
		ID:             10,
		Path:           "House/Track One.mp3",
		Source:         "sftp",
		Format:         "mp3",
		PlayableReason: "native",
		FileSize:       int64(len(payload)),
		MtimeUnix:      1700000000,
	}
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			obj, rerr := comp.Resolve(ctx, track, false)
			if rerr != nil {
				errs <- rerr
				return
			}
			rc, oerr := obj.Open(ctx)
			if oerr != nil {
				errs <- oerr
				return
			}
			got, readErr := io.ReadAll(rc)
			_ = rc.Close()
			if readErr != nil || !bytes.Equal(got, payload) {
				errs <- errors.New("payload mismatch")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent SFTP resolve error: %v", e)
	}
	if got := mock.opens.Load(); got != 1 {
		t.Fatalf("expected singleflight to limit remote opens to 1, got %d", got)
	}

	// 3. Second resolve serves straight from LRU cache.
	if _, err := comp.Resolve(ctx, track, false); err != nil {
		t.Fatalf("cached resolve error: %v", err)
	}
	if got := mock.opens.Load(); got != 1 {
		t.Fatalf("expected cached resolve to avoid opener, got %d", got)
	}
}

func TestSFTPProviderMissingSecretNonFatal(t *testing.T) {
	t.Parallel()
	cache, err := NewLRUCache(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cache.Close() }()

	prov, err := NewSFTPProvider(SFTPConfig{
		Host:           "192.168.10.25",
		Port:           22,
		User:           "reader",
		Root:           "/volume1/music",
		KeyFile:        "/nonexistent/id_ed25519",
		KnownHostsFile: "/nonexistent/known_hosts",
		Cache:          cache,
		DisableFFmpeg:  true,
	})
	if err != nil {
		t.Fatalf("expected non-fatal return when SSH secret files are absent, got %v", err)
	}
	if prov.Capabilities().SFTP {
		t.Fatal("expected Capabilities().SFTP == false when secret files missing")
	}
	if _, err := prov.Resolve(context.Background(), catalog.Track{
		Path:           "song.mp3",
		Source:         "sftp",
		Format:         "mp3",
		PlayableReason: "native",
	}, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when SFTP not ready, got %v", err)
	}
}

func TestSSHExecOpenerRealSSHAndKnownHostsVerification(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()

	// Generate client ed25519 key pair.
	clientPub, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientPEMBlock, err := ssh.MarshalPrivateKey(clientPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(tmp, "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(clientPEMBlock), 0o600); err != nil {
		t.Fatal(err)
	}
	clientSSHPub, err := ssh.NewPublicKey(clientPub)
	if err != nil {
		t.Fatal(err)
	}

	// Generate server host key pair & wrong host key pair.
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	wrongPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wrongSSHPub, err := ssh.NewPublicKey(wrongPub)
	if err != nil {
		t.Fatal(err)
	}

	expectedAudio := []byte("ID3\x04\x00\x00\x00\x00\x00\x00REAL_SSH_TRACK_DATA")
	targetPath := "/volume1/music/Daft's Set/track.mp3"

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	srvCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if conn.User() == "media" && bytes.Equal(key.Marshal(), clientSSHPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unauthorized")
		},
	}
	srvCfg.AddHostKey(hostSigner)

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveMockSSHConn(c, srvCfg, map[string][]byte{targetPath: expectedAudio})
		}
	}()

	// Write matching known_hosts entry.
	khPath := filepath.Join(tmp, "known_hosts")
	khLine := fmt.Sprintf("[127.0.0.1]:%d %s", port, string(ssh.MarshalAuthorizedKey(hostSigner.PublicKey())))
	if err := os.WriteFile(khPath, []byte(khLine), 0o600); err != nil {
		t.Fatal(err)
	}

	cache, err := NewLRUCache(filepath.Join(tmp, "cache"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cache.Close() }()

	prov, err := NewSFTPProvider(SFTPConfig{
		Host:                 "127.0.0.1",
		Port:                 port,
		User:                 "media",
		Root:                 "/volume1/music",
		KeyFile:              keyPath,
		KnownHostsFile:       khPath,
		Cache:                cache,
		DisableFFmpeg:        true,
		allowLoopbackForTest: true,
	})
	if err != nil {
		t.Fatalf("NewSFTPProvider: %v", err)
	}
	defer func() { _ = prov.Close() }()

	ctx := context.Background()
	obj, err := prov.Resolve(ctx, catalog.Track{
		ID:             1,
		Path:           "Daft's Set/track.mp3",
		Source:         "sftp",
		Format:         "mp3",
		PlayableReason: "native",
	}, false)
	if err != nil {
		t.Fatalf("Resolve over real SSH failed: %v", err)
	}
	rc, err := obj.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, expectedAudio) {
		t.Fatalf("SSH audio mismatch: err=%v len=%d", err, len(got))
	}

	// Missing remote file returns ErrNotFound instead of caching an empty blob.
	if _, err := prov.Resolve(ctx, catalog.Track{
		ID:             2,
		Path:           "missing.mp3",
		Source:         "sftp",
		Format:         "mp3",
		PlayableReason: "native",
	}, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing remote file, got %v", err)
	}

	// Mismatched host key in known_hosts must fail closed!
	badKHPath := filepath.Join(tmp, "known_hosts_bad")
	badLine := fmt.Sprintf("[127.0.0.1]:%d %s", port, string(ssh.MarshalAuthorizedKey(wrongSSHPub)))
	if err := os.WriteFile(badKHPath, []byte(badLine), 0o600); err != nil {
		t.Fatal(err)
	}
	badCache, err := NewLRUCache(filepath.Join(tmp, "badcache"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = badCache.Close() }()

	badProv, err := NewSFTPProvider(SFTPConfig{
		Host:                 "127.0.0.1",
		Port:                 port,
		User:                 "media",
		Root:                 "/volume1/music",
		KeyFile:              keyPath,
		KnownHostsFile:       badKHPath,
		Cache:                badCache,
		DisableFFmpeg:        true,
		allowLoopbackForTest: true,
	})
	if err != nil {
		t.Fatalf("NewSFTPProvider bad known_hosts: %v", err)
	}
	defer func() { _ = badProv.Close() }()

	if _, err := badProv.Resolve(ctx, catalog.Track{
		ID:             3,
		Path:           "Daft's Set/track.mp3",
		Source:         "sftp",
		Format:         "mp3",
		PlayableReason: "native",
	}, false); err == nil {
		t.Fatal("expected fail-closed host key error when known_hosts mismatches server key")
	}
}

func serveMockSSHConn(c net.Conn, cfg *ssh.ServerConfig, files map[string][]byte) {
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		_ = c.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			_ = newChan.Reject(ssh.UnknownChannelType, "unknown channel type")
			continue
		}
		ch, requests, err := newChan.Accept()
		if err != nil {
			continue
		}
		go func(ch ssh.Channel, reqs <-chan *ssh.Request) {
			defer ch.Close()
			for req := range reqs {
				if req.Type != "exec" {
					_ = req.Reply(false, nil)
					continue
				}
				var payload struct{ Cmd string }
				_ = ssh.Unmarshal(req.Payload, &payload)
				_ = req.Reply(true, nil)

				exitCode := uint32(0)
				matched := false
				for p, data := range files {
					if payload.Cmd == "cat -- "+shellSingleQuotePOSIX(p) {
						_, _ = ch.Write(data)
						matched = true
						break
					}
				}
				if !matched {
					_, _ = fmt.Fprintf(ch.Stderr(), "cat: No such file or directory\n")
					exitCode = 1
				}
				var status [4]byte
				binary.BigEndian.PutUint32(status[:], exitCode)
				_, _ = ch.SendRequest("exit-status", false, status[:])
				if !strings.Contains(payload.Cmd, "keepalive") {
					return
				}
			}
		}(ch, requests)
	}
}

func TestSSHExecOpenerSelectsPinnedHostKeyAlgorithm(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()

	clientPub, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientPEMBlock, err := ssh.MarshalPrivateKey(clientPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(tmp, "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(clientPEMBlock), 0o600); err != nil {
		t.Fatal(err)
	}
	clientSSHPub, err := ssh.NewPublicKey(clientPub)
	if err != nil {
		t.Fatal(err)
	}

	// Register an unpinned ECDSA host key first and a pinned ed25519 host key second.
	ecdsaPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecdsaSigner, err := ssh.NewSignerFromKey(ecdsaPriv)
	if err != nil {
		t.Fatal(err)
	}
	_, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edSigner, err := ssh.NewSignerFromKey(edPriv)
	if err != nil {
		t.Fatal(err)
	}

	expectedAudio := []byte("ID3\x04\x00\x00\x00\x00\x00\x00PINNED_ALGO_AUDIO")
	targetPath := "/volume1/music/NAS/pinned.mp3"

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	srvCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if conn.User() == "media" && bytes.Equal(key.Marshal(), clientSSHPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unauthorized")
		},
	}
	srvCfg.AddHostKey(ecdsaSigner)
	srvCfg.AddHostKey(edSigner)

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveMockSSHConn(c, srvCfg, map[string][]byte{targetPath: expectedAudio})
		}
	}()

	// Pin only the ed25519 host key in known_hosts.
	khPath := filepath.Join(tmp, "known_hosts")
	khLine := fmt.Sprintf("[127.0.0.1]:%d %s", port, string(ssh.MarshalAuthorizedKey(edSigner.PublicKey())))
	if err := os.WriteFile(khPath, []byte(khLine), 0o600); err != nil {
		t.Fatal(err)
	}

	opener, err := newSSHExecOpener("127.0.0.1", port, "media", keyPath, khPath, true)
	if err != nil {
		t.Fatalf("newSSHExecOpener: %v", err)
	}
	defer func() { _ = opener.Close() }()

	if len(opener.hostKeyAlgos) != 1 || opener.hostKeyAlgos[0] != ssh.KeyAlgoED25519 {
		t.Fatalf("expected pinned HostKeyAlgorithms=[%s], got %v", ssh.KeyAlgoED25519, opener.hostKeyAlgos)
	}

	rc, err := opener.OpenRemoteFile(context.Background(), targetPath)
	if err != nil {
		t.Fatalf("OpenRemoteFile failed when server also offered unpinned ECDSA key: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, expectedAudio) {
		t.Fatalf("unexpected SSH payload: err=%v len=%d", err, len(got))
	}
}
