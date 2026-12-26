package scanner

import (
	"strconv"
	"strings"
)

// musicalToCamelot maps normalized musical key names (sharp/flat/major/minor) to Camelot notation.
var musicalToCamelot = map[string]string{
	// Minor keys (A wheel)
	"abm": "1A", "g#m": "1A", "abmin": "1A", "g#min": "1A", "abminor": "1A", "g#minor": "1A",
	"ebm": "2A", "d#m": "2A", "ebmin": "2A", "d#min": "2A", "ebminor": "2A", "d#minor": "2A",
	"bbm": "3A", "a#m": "3A", "bbmin": "3A", "a#min": "3A", "bbminor": "3A", "a#minor": "3A",
	"fm": "4A", "fmin": "4A", "fminor": "4A",
	"cm": "5A", "cmin": "5A", "cminor": "5A",
	"gm": "6A", "gmin": "6A", "gminor": "6A",
	"dm": "7A", "dmin": "7A", "dminor": "7A",
	"am": "8A", "amin": "8A", "aminor": "8A",
	"em": "9A", "emin": "9A", "eminor": "9A",
	"bm": "10A", "bmin": "10A", "bminor": "10A",
	"f#m": "11A", "gbm": "11A", "f#min": "11A", "gbmin": "11A", "f#minor": "11A", "gbminor": "11A",
	"c#m": "12A", "dbm": "12A", "c#min": "12A", "dbmin": "12A", "c#minor": "12A", "dbminor": "12A",

	// Major keys (B wheel)
	"b": "1B", "bmaj": "1B", "bmajor": "1B", "cb": "1B", "cbmaj": "1B", "cbmajor": "1B",
	"f#": "2B", "gb": "2B", "f#maj": "2B", "gbmaj": "2B", "f#major": "2B", "gbmajor": "2B",
	"db": "3B", "c#": "3B", "dbmaj": "3B", "c#maj": "3B", "dbmajor": "3B", "c#major": "3B",
	"ab": "4B", "g#": "4B", "abmaj": "4B", "g#maj": "4B", "abmajor": "4B", "g#major": "4B",
	"eb": "5B", "d#": "5B", "ebmaj": "5B", "d#maj": "5B", "ebmajor": "5B", "d#major": "5B",
	"bb": "6B", "a#": "6B", "bbmaj": "6B", "a#maj": "6B", "bbmajor": "6B", "a#major": "6B",
	"f": "7B", "fmaj": "7B", "fmajor": "7B",
	"c": "8B", "cmaj": "8B", "cmajor": "8B",
	"g": "9B", "gmaj": "9B", "gmajor": "9B",
	"d": "10B", "dmaj": "10B", "dmajor": "10B",
	"a": "11B", "amaj": "11B", "amajor": "11B",
	"e": "12B", "emaj": "12B", "emajor": "12B",
}

// NormalizeKeyToCamelot converts either Camelot notation ("8A", "12B") or
// standard musical key names ("Am", "F#m", "C", "Bb minor") into canonical Camelot ("1A".."12B").
// Returns "" if the input cannot be recognized.
func NormalizeKeyToCamelot(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	upper := strings.ToUpper(s)
	if len(upper) >= 2 && len(upper) <= 3 {
		last := upper[len(upper)-1]
		if last == 'A' || last == 'B' {
			if n, err := strconv.Atoi(upper[:len(upper)-1]); err == nil && n >= 1 && n <= 12 {
				return strconv.Itoa(n) + string(last)
			}
		}
	}
	// Handle Open Key notation ("1d".."12d" -> major B, "1m".."12m" -> minor A; offset by +7 mod 12).
	lower := strings.ToLower(s)
	lower = strings.ReplaceAll(lower, " ", "")
	lower = strings.ReplaceAll(lower, "-", "")
	lower = strings.ReplaceAll(lower, "♯", "#")
	lower = strings.ReplaceAll(lower, "♭", "b")
	if cam, ok := musicalToCamelot[lower]; ok {
		return cam
	}
	return ""
}

// id3v1Genres covers standard ID3v1 genre indices 0..79 (plus common electronic extensions).
var id3v1Genres = map[int]string{
	0: "Blues", 1: "Classic Rock", 2: "Country", 3: "Dance", 4: "Disco",
	5: "Funk", 6: "Grunge", 7: "Hip-Hop", 8: "Jazz", 9: "Metal",
	10: "New Age", 11: "Oldies", 12: "Other", 13: "Pop", 14: "R&B",
	15: "Rap", 16: "Reggae", 17: "Rock", 18: "Techno", 19: "Industrial",
	20: "Alternative", 21: "Ska", 22: "Death Metal", 23: "Pranks", 24: "Soundtrack",
	25: "Euro-Techno", 26: "Ambient", 27: "Trip-Hop", 28: "Vocal", 29: "Jazz+Funk",
	30: "Fusion", 31: "Trance", 32: "Classical", 33: "Instrumental", 34: "Acid",
	35: "House", 36: "Game", 37: "Sound Clip", 38: "Gospel", 39: "Noise",
	40: "Alt. Rock", 41: "Bass", 42: "Soul", 43: "Punk", 44: "Space",
	45: "Meditative", 46: "Instrumental Pop", 47: "Instrumental Rock", 48: "Ethnic",
	49: "Gothic", 50: "Darkwave", 51: "Techno-Industrial", 52: "Electronic",
	53: "Pop-Folk", 54: "Eurodance", 55: "Dream", 56: "Southern Rock", 57: "Comedy",
	58: "Cult", 59: "Gangsta", 60: "Top 40", 61: "Christian Rap", 62: "Pop/Funk",
	63: "Jungle", 64: "Native American", 65: "Cabaret", 66: "New Wave",
	67: "Psychedelic", 68: "Rave", 69: "Showtunes", 70: "Trailer", 71: "Lo-Fi",
	72: "Tribal", 73: "Acid Punk", 74: "Acid Jazz", 75: "Polka", 76: "Retro",
	77: "Musical", 78: "Rock & Roll", 79: "Hard Rock",
	125: "Dance Hall", 126: "Goa", 127: "Drum & Bass", 128: "Club-House",
	129: "Hardcore", 130: "Terror", 131: "Indie", 132: "BritPop",
	146: "Synthpop",
}

func normalizeID3Genre(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "(") {
		if end := strings.IndexByte(s, ')'); end > 1 {
			numStr := s[1:end]
			if idx, err := strconv.Atoi(numStr); err == nil {
				rest := strings.TrimSpace(s[end+1:])
				if rest != "" {
					return rest
				}
				if g, ok := id3v1Genres[idx]; ok {
					return g
				}
			}
		}
	}
	if idx, err := strconv.Atoi(s); err == nil {
		if g, ok := id3v1Genres[idx]; ok {
			return g
		}
	}
	return s
}
