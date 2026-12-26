package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

const (
	// IAPAssertionHeader is injected by Google Cloud Identity-Aware Proxy.
	IAPAssertionHeader = "X-Goog-IAP-JWT-Assertion"
	// DefaultIAPJWKsURL hosts Google's ES256 public keys for verifying IAP JWT assertions.
	DefaultIAPJWKsURL  = "https://www.gstatic.com/iap/verify/public_key-jwk"
	iapIssuer          = "https://cloud.google.com/iap"
	jwkCacheTTL        = time.Hour
	jwkRefreshCooldown = 60 * time.Second
)

var (
	ErrIAPMissingHeader   = errors.New("missing IAP authentication assertion")
	ErrIAPUnauthorized    = errors.New("IAP user is not in allowlist")
	ErrIAPInvalidToken    = errors.New("invalid IAP JWT assertion")
	ErrIAPUnknownKey      = errors.New("unknown IAP signing key id")
	ErrIAPInvalidAudience = errors.New("IAP JWT audience mismatch")
)

// IAPConfig configures Google Cloud Identity-Aware Proxy JWT verification.
type IAPConfig struct {
	Audience        string
	JWKsURL         string
	Allowlist       emailAllowlist
	AdminAllowlist  emailAllowlist
	AllowPublicDemo bool
}

type jwkRefreshCall struct {
	done chan struct{}
	err  error
}

// IAPVerifier verifies ES256 X-Goog-IAP-JWT-Assertion headers using a 1h/60s JWK cache.
type IAPVerifier struct {
	cfg             IAPConfig
	httpClient      *http.Client
	refreshCooldown time.Duration
	now             func() time.Time

	mu             sync.RWMutex
	keys           map[string]*ecdsa.PublicKey
	fetchedAt      time.Time
	lastRefreshErr error

	refreshMu          sync.Mutex
	inFlight           *jwkRefreshCall
	lastRefreshAttempt time.Time
}

// NewIAPVerifier constructs an IAPVerifier with a 1-hour JWK cache and 60s refresh cooldown.
func NewIAPVerifier(cfg IAPConfig) *IAPVerifier {
	if strings.TrimSpace(cfg.JWKsURL) == "" {
		cfg.JWKsURL = DefaultIAPJWKsURL
	}
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSHandshakeTimeout: 5 * time.Second,
	}
	if cfg.JWKsURL == DefaultIAPJWKsURL {
		transport.DialContext = security.SafeOutboundDialer(false).DialContext
	}
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &IAPVerifier{
		cfg:             cfg,
		httpClient:      client,
		refreshCooldown: jwkRefreshCooldown,
		now:             time.Now,
		keys:            make(map[string]*ecdsa.PublicKey),
	}
}

// Configured reports whether an IAP audience is set.
func (v *IAPVerifier) Configured() bool {
	return strings.TrimSpace(v.cfg.Audience) != ""
}

// VerifyRequest extracts and verifies the IAP ES256 JWT assertion on r.
func (v *IAPVerifier) VerifyRequest(ctx context.Context, r *http.Request) (*Principal, error) {
	token := strings.TrimSpace(r.Header.Get(IAPAssertionHeader))
	if token == "" {
		return nil, ErrIAPMissingHeader
	}
	return v.VerifyToken(ctx, token, v.now().UTC())
}

// VerifyToken cryptographically verifies a raw ES256 IAP JWT assertion.
func (v *IAPVerifier) VerifyToken(ctx context.Context, token string, now time.Time) (*Principal, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, ErrIAPInvalidToken
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, ErrIAPInvalidToken
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil || header.Alg != "ES256" || header.Kid == "" {
		return nil, ErrIAPInvalidToken
	}

	pubKey, err := v.getKey(ctx, header.Kid)
	if err != nil {
		return nil, err
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sigBytes) != 64 {
		return nil, ErrIAPInvalidToken
	}
	rInt := new(big.Int).SetBytes(sigBytes[:32])
	sInt := new(big.Int).SetBytes(sigBytes[32:])

	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pubKey, digest[:], rInt, sInt) {
		return nil, ErrIAPInvalidToken
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, ErrIAPInvalidToken
	}
	var claims struct {
		Iss   string `json:"iss"`
		Aud   string `json:"aud"`
		Sub   string `json:"sub"`
		Email string `json:"email"`
		Exp   int64  `json:"exp"`
		Iat   int64  `json:"iat"`
		Nbf   int64  `json:"nbf"`
	}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, ErrIAPInvalidToken
	}

	if claims.Iss != iapIssuer {
		return nil, ErrIAPInvalidToken
	}
	if !v.matchesAudience(claims.Aud) {
		return nil, ErrIAPInvalidAudience
	}

	unixNow := now.Unix()
	if claims.Exp <= unixNow-30 || claims.Iat <= 0 || claims.Iat > unixNow+30 {
		return nil, ErrIAPInvalidToken
	}
	if claims.Nbf > 0 && claims.Nbf > unixNow+30 {
		return nil, ErrIAPInvalidToken
	}

	email := strings.ToLower(strings.TrimSpace(claims.Email))
	if !v.isEmailAllowed(email) {
		return nil, ErrIAPUnauthorized
	}

	sub := claims.Sub
	if sub == "" {
		sub = email
	}
	return &Principal{
		Subject:    sub,
		Email:      email,
		Name:       email,
		AuthMethod: "iap",
		IsAdmin:    v.isAdminEmail(email),
	}, nil
}

func (v *IAPVerifier) isEmailAllowed(email string) bool {
	if !v.cfg.Allowlist.empty() {
		return v.cfg.Allowlist.allowed(email) || v.cfg.AdminAllowlist.allowed(email)
	}
	return v.cfg.AllowPublicDemo && strings.TrimSpace(email) != ""
}

func (v *IAPVerifier) isAdminEmail(email string) bool {
	if !v.cfg.AdminAllowlist.empty() {
		return v.cfg.AdminAllowlist.allowed(email)
	}
	if v.cfg.AllowPublicDemo {
		return false
	}
	return true
}

func (v *IAPVerifier) matchesAudience(got string) bool {
	if strings.TrimSpace(v.cfg.Audience) == "" {
		return false
	}
	for _, part := range strings.Split(v.cfg.Audience, ",") {
		if aud := strings.TrimSpace(part); aud != "" && got == aud {
			return true
		}
	}
	return false
}

func (v *IAPVerifier) getKey(ctx context.Context, kid string) (*ecdsa.PublicKey, error) {
	now := v.now().UTC()
	v.mu.RLock()
	key, ok := v.keys[kid]
	fresh := !v.fetchedAt.IsZero() && now.Sub(v.fetchedAt) < jwkCacheTTL
	v.mu.RUnlock()

	if ok && fresh {
		return key, nil
	}

	if err := v.refreshKeys(ctx); err != nil {
		if ok {
			return key, nil
		}
		return nil, err
	}

	v.mu.RLock()
	key, ok = v.keys[kid]
	lastErr := v.lastRefreshErr
	hasKeys := len(v.keys) > 0
	v.mu.RUnlock()
	if !ok {
		if !hasKeys && lastErr != nil {
			return nil, lastErr
		}
		return nil, ErrIAPUnknownKey
	}
	return key, nil
}

func (v *IAPVerifier) refreshKeys(ctx context.Context) error {
	v.refreshMu.Lock()
	if call := v.inFlight; call != nil {
		v.refreshMu.Unlock()
		select {
		case <-call.done:
			return call.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	now := v.now().UTC()
	v.mu.RLock()
	hasKeys := len(v.keys) > 0
	v.mu.RUnlock()
	if hasKeys && !v.lastRefreshAttempt.IsZero() && now.Sub(v.lastRefreshAttempt) < v.refreshCooldown {
		v.refreshMu.Unlock()
		return nil
	}
	if err := ctx.Err(); err != nil {
		v.refreshMu.Unlock()
		return err
	}

	call := &jwkRefreshCall{done: make(chan struct{})}
	v.inFlight = call
	v.refreshMu.Unlock()

	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	err := v.fetchAndStoreKeys(fetchCtx)
	cancel()

	v.mu.Lock()
	v.lastRefreshErr = err
	v.mu.Unlock()

	v.refreshMu.Lock()
	if err == nil {
		v.lastRefreshAttempt = v.now().UTC()
	}
	call.err = err
	v.inFlight = nil
	close(call.done)
	v.refreshMu.Unlock()

	return err
}

func (v *IAPVerifier) fetchAndStoreKeys(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.cfg.JWKsURL, nil)
	if err != nil {
		return err
	}
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("fetch IAP JWKs: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch IAP JWKs status %d", resp.StatusCode)
	}

	var jwks struct {
		Keys []struct {
			Kid string `json:"kid"`
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			X   string `json:"x"`
			Y   string `json:"y"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&jwks); err != nil {
		return fmt.Errorf("decode IAP JWKs: %w", err)
	}

	parsed := make(map[string]*ecdsa.PublicKey, len(jwks.Keys))
	for _, k := range jwks.Keys {
		if k.Kty != "EC" || k.Crv != "P-256" || k.Kid == "" {
			continue
		}
		xBytes, err1 := base64.RawURLEncoding.DecodeString(k.X)
		yBytes, err2 := base64.RawURLEncoding.DecodeString(k.Y)
		if err1 != nil || err2 != nil || len(xBytes) == 0 || len(xBytes) > 32 || len(yBytes) == 0 || len(yBytes) > 32 {
			continue
		}
		pub := &ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(xBytes),
			Y:     new(big.Int).SetBytes(yBytes),
		}
		if !pub.Curve.IsOnCurve(pub.X, pub.Y) {
			continue
		}
		parsed[k.Kid] = pub
	}
	if len(parsed) == 0 {
		return errors.New("IAP JWK set contained no valid P-256 keys")
	}

	v.mu.Lock()
	v.keys = parsed
	v.fetchedAt = v.now().UTC()
	v.lastRefreshErr = nil
	v.mu.Unlock()
	return nil
}
