package catalog

import (
	"bytes"
	"path/filepath"
	"strconv"
	"strings"
)

// Canonical format names returned by ClassifyFormat.
const (
	FormatMP3  = "mp3"
	FormatM4A  = "m4a"
	FormatAAC  = "aac"
	FormatOGG  = "ogg"
	FormatOPUS = "opus"
	FormatWAV  = "wav"
	FormatAIFF = "aiff"
	FormatFLAC = "flac"
	FormatWMA  = "wma"
	FormatM4P  = "m4p"
)

// Canonical playability reasons returned by ClassifyFormat.
const (
	PlayableNative      = "native"
	PlayableTranscode   = "transcode"
	PlayableDRMM4P      = "drm_m4p"
	PlayableUnsupported = "unsupported"
)

var (
	nativeFormats = map[string]struct{}{
		FormatMP3:  {},
		FormatM4A:  {},
		FormatAAC:  {},
		FormatWAV:  {},
		FormatFLAC: {},
	}
	transcodeFormats = map[string]struct{}{
		FormatOGG:  {},
		FormatOPUS: {},
		FormatAIFF: {},
		FormatWMA:  {},
	}
	// ASF/WMA header GUID: 30 26 B2 75 8E 66 CF 11 A6 D9 00 AA 00 62 CE 6C
	asfHeaderMagic = []byte{0x30, 0x26, 0xB2, 0x75, 0x8E, 0x66, 0xCF, 0x11}
)

// ClassifyFormat unifies audio container/codec classification across scanner,
// catalog, media streaming, and set planning.
//
// Returns (format, playableReason) where:
//   - format is one of mp3|m4a|aac|ogg|opus|wav|aiff|flac|wma|m4p (or normalized extension)
//   - playableReason is one of native|transcode|drm_m4p|unsupported
//
// Both ".m4p" paths and MP4 headers containing "M4P " brand or "drms"/"sinf"
// FairPlay DRM atoms are classified as ("m4p", "drm_m4p").
func ClassifyFormat(extOrPath string, header []byte) (string, string) {
	ext := normalizeExt(extOrPath)

	// Explicit .m4p extension is always DRM-blocked.
	if ext == FormatM4P {
		return FormatM4P, PlayableDRMM4P
	}

	// Inspect header magic / DRM atoms.
	if hdrFmt, isDRM := inspectHeader(header); isDRM {
		return FormatM4P, PlayableDRMM4P
	} else if hdrFmt != "" {
		// Header strongly identifies container; keep specific sub-format when compatible
		// (e.g., .opus inside OggS, or .m4a vs .aac).
		if ext == "" || ext == FormatMP3 && hdrFmt != FormatMP3 || hdrFmt == FormatOPUS {
			ext = hdrFmt
		} else if ext == "mp4" {
			ext = FormatM4A
		}
	}

	if ext == "mp4" {
		ext = FormatM4A
	} else if ext == "aif" || ext == "aifc" {
		ext = FormatAIFF
	}

	if ext == "" {
		return "", PlayableUnsupported
	}
	if _, ok := nativeFormats[ext]; ok {
		return ext, PlayableNative
	}
	if _, ok := transcodeFormats[ext]; ok {
		return ext, PlayableTranscode
	}
	return ext, PlayableUnsupported
}

func normalizeExt(extOrPath string) string {
	s := strings.TrimSpace(extOrPath)
	if s == "" {
		return ""
	}
	if strings.ContainsAny(s, "/\\.") {
		if idx := strings.LastIndexByte(s, '.'); idx >= 0 {
			s = s[idx+1:]
		} else {
			s = filepath.Ext(s)
			s = strings.TrimPrefix(s, ".")
		}
	}
	s = strings.ToLower(strings.TrimPrefix(s, "."))
	switch s {
	case "mp4":
		return FormatM4A
	case "aif", "aifc":
		return FormatAIFF
	default:
		return s
	}
}

func inspectHeader(header []byte) (format string, isDRM bool) {
	if len(header) < 4 {
		return "", false
	}

	// Check MP4/QuickTime ftyp box and DRM atoms (M4P, drms, sinf).
	if len(header) >= 12 && string(header[4:8]) == "ftyp" {
		brand := string(header[8:12])
		if brand == "M4P " || bytes.Contains(header, []byte("drms")) || bytes.Contains(header, []byte("sinf")) {
			return FormatM4P, true
		}
		return FormatM4A, false
	}
	if bytes.Contains(header, []byte("drms")) || bytes.Contains(header, []byte("sinf")) {
		// Guard against false positives in arbitrary binary tags by checking MP4 box context.
		if bytes.Contains(header, []byte("moov")) || bytes.Contains(header, []byte("ftyp")) ||
			bytes.Contains(header, []byte("stsd")) || bytes.Contains(header, []byte("mp4a")) {
			return FormatM4P, true
		}
	}

	if bytes.HasPrefix(header, []byte("fLaC")) {
		return FormatFLAC, false
	}
	if bytes.HasPrefix(header, []byte("OggS")) {
		if bytes.Contains(header, []byte("OpusHead")) {
			return FormatOPUS, false
		}
		return FormatOGG, false
	}
	if len(header) >= 12 && bytes.HasPrefix(header, []byte("RIFF")) && string(header[8:12]) == "WAVE" {
		return FormatWAV, false
	}
	if len(header) >= 12 && bytes.HasPrefix(header, []byte("FORM")) &&
		(string(header[8:12]) == "AIFF" || string(header[8:12]) == "AIFC") {
		return FormatAIFF, false
	}
	if len(header) >= 8 && bytes.Equal(header[:8], asfHeaderMagic) {
		return FormatWMA, false
	}
	if bytes.HasPrefix(header, []byte("ID3")) {
		return FormatMP3, false
	}
	// MPEG audio / ADTS AAC syncword check.
	if header[0] == 0xFF && (header[1]&0xE0) == 0xE0 {
		layer := (header[1] >> 1) & 0x03
		if layer == 0 {
			return FormatAAC, false
		}
		return FormatMP3, false
	}
	return "", false
}

// ParseCamelot parses a Camelot key ("1A".."12B", case-insensitive) into its
// wheel number (1..12) and mode ('A' or 'B'). Returns ok=false if invalid.
func ParseCamelot(key string) (num int, mode byte, ok bool) {
	s := strings.ToUpper(strings.TrimSpace(key))
	if len(s) < 2 || len(s) > 3 {
		return 0, 0, false
	}
	m := s[len(s)-1]
	if m != 'A' && m != 'B' {
		return 0, 0, false
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil || n < 1 || n > 12 {
		return 0, 0, false
	}
	return n, m, true
}

// CamelotCompatibility computes harmonic mixing compatibility between two
// Camelot keys in [0.0, 1.0]:
//   - 1.0: exact match (e.g. 8A -> 8A)
//   - 0.9: adjacent +/-1 same letter (7A/9A) or relative A<->B (8B)
//   - 0.7: energy boost +2 same letter (10A from 8A)
//   - 0.0: incompatible or unknown key
func CamelotCompatibility(a, b string) float64 {
	n1, m1, ok1 := ParseCamelot(a)
	n2, m2, ok2 := ParseCamelot(b)
	if !ok1 || !ok2 {
		return 0.0
	}
	if n1 == n2 && m1 == m2 {
		return 1.0
	}
	if n1 == n2 && m1 != m2 {
		return 0.9
	}
	if m1 == m2 {
		fwd := (n2 - n1 + 12) % 12
		bwd := (n1 - n2 + 12) % 12
		if fwd == 1 || bwd == 1 {
			return 0.9
		}
		if fwd == 2 {
			return 0.7
		}
	}
	return 0.0
}

// CompatibleCamelotKeys returns all Camelot keys compatible with key along with
// their compatibility scores, ordered from highest to lowest score.
func CompatibleCamelotKeys(key string) map[string]float64 {
	n, m, ok := ParseCamelot(key)
	if !ok {
		return nil
	}
	otherMode := byte('B')
	if m == 'B' {
		otherMode = 'A'
	}
	wrap := func(v int) int {
		return ((v - 1 + 12) % 12) + 1
	}
	fmtKey := func(num int, mode byte) string {
		return strconv.Itoa(num) + string(mode)
	}
	return map[string]float64{
		fmtKey(n, m):          1.0,
		fmtKey(wrap(n+1), m):  0.9,
		fmtKey(wrap(n-1), m):  0.9,
		fmtKey(n, otherMode):  0.9,
		fmtKey(wrap(n+2), m):  0.7,
	}
}
