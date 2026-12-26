package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

const (
	SessionCookieName    = "djayjay_session"
	OAuthStateCookieName = "djayjay_oauth_state"

	subkeyLabelSessionHMAC    = "djayjay:v1:session-hmac"
	subkeyLabelOAuthAESGCM    = "djayjay:v1:oauth-aes-gcm"
	subkeyLabelStateAESGCM    = "djayjay:v1:oauth-state-aes-gcm"
)

type contextKey struct{}

// Principal represents an authenticated (or demo) user identity.
type Principal struct {
	Subject    string `json:"subject"`
	Email      string `json:"email"`
	Name       string `json:"name"`
	Picture    string `json:"picture,omitempty"`
	AuthMethod string `json:"auth_method"`
	IsAdmin    bool   `json:"is_admin"`
}

// ContextWithPrincipal returns a copy of ctx carrying p.
func ContextWithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, contextKey{}, p)
}

// PrincipalFromContext extracts the Principal stored in ctx, if any.
func PrincipalFromContext(ctx context.Context) (*Principal, bool) {
	if ctx == nil {
		return nil, false
	}
	p, ok := ctx.Value(contextKey{}).(*Principal)
	return p, ok && p != nil
}

// DeriveSubkey derives a 32-byte domain-separated subkey from master using HKDF-SHA256 (RFC 5869).
func DeriveSubkey(master []byte, label string) []byte {
	extract := hmac.New(sha256.New, []byte(label))
	_, _ = extract.Write(master)
	prk := extract.Sum(nil)

	expand := hmac.New(sha256.New, prk)
	_, _ = expand.Write([]byte(label))
	_, _ = expand.Write([]byte{0x01})
	return expand.Sum(nil)
}

func resolveMasterSecret(secret string) ([]byte, error) {
	if strings.TrimSpace(secret) != "" {
		return []byte(secret), nil
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("generate ephemeral session secret: %w", err)
	}
	return buf, nil
}

func macHex(key []byte, payload string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func verifyMACHex(key []byte, payload, sigHex string) bool {
	got, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}
	expected := hmac.New(sha256.New, key)
	_, _ = expected.Write([]byte(payload))
	return hmac.Equal(got, expected.Sum(nil))
}

type emailAllowlist struct {
	emails  map[string]struct{}
	domains map[string]struct{}
}

func newEmailAllowlist(emails, domains []string) emailAllowlist {
	al := emailAllowlist{
		emails:  make(map[string]struct{}, len(emails)),
		domains: make(map[string]struct{}, len(domains)),
	}
	for _, e := range emails {
		if clean := strings.ToLower(strings.TrimSpace(e)); clean != "" {
			al.emails[clean] = struct{}{}
		}
	}
	for _, d := range domains {
		clean := strings.ToLower(strings.TrimSpace(d))
		clean = strings.TrimPrefix(clean, "@")
		if clean != "" {
			al.domains[clean] = struct{}{}
		}
	}
	return al
}

func (a emailAllowlist) empty() bool {
	return len(a.emails) == 0 && len(a.domains) == 0
}

func (a emailAllowlist) allowed(email string) bool {
	clean := strings.ToLower(strings.TrimSpace(email))
	if clean == "" || a.empty() {
		return false
	}
	if _, ok := a.emails[clean]; ok {
		return true
	}
	at := strings.LastIndexByte(clean, '@')
	if at <= 0 || at >= len(clean)-1 {
		return false
	}
	domain := clean[at+1:]
	_, ok := a.domains[domain]
	return ok
}

func isRequestHTTPS(r *http.Request, trustedProxies []*net.IPNet, publicBaseURL string) bool {
	if security.IsRequestHTTPS(r, trustedProxies) {
		return true
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(publicBaseURL)), "https://")
}
