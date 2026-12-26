package security

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	redactedPlaceholder    = "[REDACTED]"
	redactedJWTPlaceholder = "[REDACTED_JWT]"
)

var (
	reBearer      = regexp.MustCompile(`(?i)(bearer\s+)([A-Za-z0-9._~+/=-]{4,})`)
	reJWT         = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*`)
	reQuerySecret = regexp.MustCompile(`(?i)([?&](?:token|access_token|refresh_token|id_token|secret|key|api_key|apikey|password|auth|sig|signature|x-goog-signature|x-goog-credential)=)([^&\s#]+)`)
	reStreamTrack = regexp.MustCompile(`(/stream/track/)([^/?#\s/]+)`)
	reStreamLive  = regexp.MustCompile(`(/stream/live/)([^/?#\s/.]+)(\.[^/?#\s]*)?`)
)

// RedactTokens scrubs Bearer credentials, JWTs, sensitive query parameters, and
// capability stream URL tokens from s. It is idempotent.
func RedactTokens(s string) string {
	if s == "" {
		return ""
	}
	out := reBearer.ReplaceAllString(s, "${1}"+redactedPlaceholder)
	out = reJWT.ReplaceAllString(out, redactedJWTPlaceholder)
	out = reQuerySecret.ReplaceAllStringFunc(out, func(match string) string {
		idx := strings.IndexByte(match, '=')
		if idx < 0 {
			return match
		}
		prefix := match[:idx+1]
		val := match[idx+1:]
		if val == redactedPlaceholder || val == redactedJWTPlaceholder {
			return match
		}
		return prefix + redactedPlaceholder
	})
	out = reStreamTrack.ReplaceAllStringFunc(out, func(match string) string {
		const pfx = "/stream/track/"
		if strings.HasPrefix(match, pfx) && match[len(pfx):] == redactedPlaceholder {
			return match
		}
		return pfx + redactedPlaceholder
	})
	out = reStreamLive.ReplaceAllStringFunc(out, func(match string) string {
		sub := reStreamLive.FindStringSubmatch(match)
		if len(sub) < 4 {
			return match
		}
		if sub[2] == redactedPlaceholder {
			return match
		}
		return sub[1] + redactedPlaceholder + sub[3]
	})
	return out
}

// SanitizeError redacts sensitive tokens, removes control characters, and truncates err to maxLen bytes.
func SanitizeError(err error, maxLen int) string {
	if err == nil {
		return ""
	}
	return sanitizeString(err.Error(), maxLen)
}

func sanitizeString(raw string, maxLen int) string {
	redacted := RedactTokens(raw)
	var b strings.Builder
	b.Grow(len(redacted))
	for _, r := range redacted {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.TrimSpace(b.String())
	if maxLen <= 0 || len(clean) <= maxLen {
		return clean
	}
	if maxLen <= 3 {
		return truncateUTF8(clean, maxLen)
	}
	return truncateUTF8(clean, maxLen-3) + "..."
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := 0
	for idx, r := range s {
		rl := utf8.RuneLen(r)
		if idx+rl > maxBytes {
			break
		}
		n = idx + rl
	}
	return s[:n]
}
