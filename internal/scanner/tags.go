package scanner

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
)

const (
	maxTagReadBytes  = 8 * 1024 * 1024 // 8 MiB max for embedded tag/art blocks
	maxFrameBytes    = 4 * 1024 * 1024 // 4 MiB max per frame/atom
	maxMP4AtomDepth  = 12
	maxID3FrameCount = 512
	maxBoxIterations = 4096
)

// TagMetadata contains normalized metadata extracted from an audio file without CGO.
type TagMetadata struct {
	Title          string
	Artist         string
	Album          string
	Genre          string
	Year           int
	DurationMs     int
	BitrateKbps    int
	SampleRate     int
	BPM            float64
	KeyCamelot     string
	Format         string
	PlayableReason string
	ArtData        []byte
	ArtMIME        string
}

// ParseAudioBytes parses audio metadata from an in-memory byte slice.
func ParseAudioBytes(data []byte, extOrName string) (TagMetadata, error) {
	return ParseAudioTags(bytes.NewReader(data), extOrName)
}

// ParseAudioTags extracts metadata, technical audio parameters, and embedded
// cover art from r using pure Go parsers (zero CGO).
func ParseAudioTags(r io.ReadSeeker, extOrName string) (TagMetadata, error) {
	var meta TagMetadata
	if r == nil {
		return meta, errors.New("scanner: nil reader")
	}

	fileSize, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return meta, err
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return meta, err
	}

	hdrLen := int64(64 * 1024)
	if fileSize < hdrLen {
		hdrLen = fileSize
	}
	hdr := make([]byte, hdrLen)
	if hdrLen > 0 {
		n, err := io.ReadFull(r, hdr)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return meta, err
		}
		hdr = hdr[:n]
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return meta, err
	}

	meta.Format, meta.PlayableReason = catalog.ClassifyFormat(extOrName, hdr)

	switch meta.Format {
	case catalog.FormatMP3:
		parseMP3(r, fileSize, &meta)
	case catalog.FormatM4A, catalog.FormatM4P:
		parseMP4(r, fileSize, &meta)
	case catalog.FormatFLAC:
		parseFLAC(r, fileSize, &meta)
	case catalog.FormatOGG, catalog.FormatOPUS:
		parseOGG(r, fileSize, &meta)
	case catalog.FormatWAV:
		parseWAV(r, fileSize, &meta)
	case catalog.FormatAIFF:
		parseAIFF(r, fileSize, &meta)
	case catalog.FormatAAC:
		parseAAC(r, fileSize, &meta)
	case catalog.FormatWMA:
		parseWMA(r, fileSize, &meta)
	}

	// Re-check DRM status if MP4 parser discovered drms/sinf deeper in moov.
	if meta.PlayableReason == catalog.PlayableDRMM4P {
		meta.Format = catalog.FormatM4P
	}

	applyFilenameFallback(extOrName, &meta)
	return meta, nil
}

func applyFilenameFallback(extOrName string, meta *TagMetadata) {
	if meta.Title != "" {
		return
	}
	base := filepath.Base(strings.TrimSpace(extOrName))
	if base == "" || base == "." || base == "/" {
		return
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		return
	}
	if meta.Artist == "" {
		if idx := strings.Index(stem, " - "); idx > 0 {
			meta.Artist = strings.TrimSpace(stem[:idx])
			meta.Title = strings.TrimSpace(stem[idx+3:])
			return
		}
	}
	meta.Title = stem
}

// --- ID3v2 / ID3v1 / MP3 ---

func readSynchsafe32(b []byte) int {
	if len(b) < 4 {
		return 0
	}
	return (int(b[0]&0x7F) << 21) | (int(b[1]&0x7F) << 14) | (int(b[2]&0x7F) << 7) | int(b[3]&0x7F)
}

func undoUnsync(b []byte) []byte {
	if !bytes.Contains(b, []byte{0xFF, 0x00}) {
		return b
	}
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		out = append(out, b[i])
		if b[i] == 0xFF && i+1 < len(b) && b[i+1] == 0x00 {
			i++
		}
	}
	return out
}

func decodeID3Text(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	enc := payload[0]
	raw := payload[1:]
	return decodeEncodedText(enc, raw)
}

func decodeEncodedText(enc byte, raw []byte) string {
	switch enc {
	case 0: // ISO-8859-1
		raw = bytes.TrimRight(raw, "\x00")
		runes := make([]rune, len(raw))
		for i, b := range raw {
			runes[i] = rune(b)
		}
		return strings.TrimSpace(string(runes))
	case 1: // UTF-16 with BOM
		if len(raw) < 2 {
			return ""
		}
		le := true
		if raw[0] == 0xFE && raw[1] == 0xFF {
			le = false
			raw = raw[2:]
		} else if raw[0] == 0xFF && raw[1] == 0xFE {
			le = true
			raw = raw[2:]
		}
		return decodeUTF16(raw, le)
	case 2: // UTF-16BE without BOM
		return decodeUTF16(raw, false)
	case 3: // UTF-8
		raw = bytes.TrimRight(raw, "\x00")
		return strings.TrimSpace(string(raw))
	default:
		raw = bytes.TrimRight(raw, "\x00")
		return strings.TrimSpace(string(raw))
	}
}

func decodeUTF16(raw []byte, littleEndian bool) string {
	if len(raw) < 2 {
		return ""
	}
	n := len(raw) / 2
	u16 := make([]uint16, 0, n)
	for i := 0; i+1 < len(raw); i += 2 {
		var v uint16
		if littleEndian {
			v = binary.LittleEndian.Uint16(raw[i : i+2])
		} else {
			v = binary.BigEndian.Uint16(raw[i : i+2])
		}
		if v == 0 {
			break
		}
		u16 = append(u16, v)
	}
	return strings.TrimSpace(string(utf16.Decode(u16)))
}

func parseYear(s string) int {
	s = strings.TrimSpace(s)
	if len(s) < 4 {
		return 0
	}
	for i := 0; i+4 <= len(s); i++ {
		sub := s[i : i+4]
		y, err := strconv.Atoi(sub)
		if err == nil && y >= 1900 && y <= 2100 {
			return y
		}
	}
	return 0
}

func parseBPM(s string) float64 {
	s = strings.TrimSpace(strings.ReplaceAll(s, ",", "."))
	if s == "" {
		return 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 20 || v > 300 {
		return 0
	}
	return v
}

func parseID3v2At(r io.ReadSeeker, offset int64, fileSize int64, meta *TagMetadata) int64 {
	if _, err := r.Seek(offset, io.SeekStart); err != nil {
		return 0
	}
	var hdr [10]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0
	}
	if string(hdr[:3]) != "ID3" {
		return 0
	}
	ver := hdr[3]
	if ver < 2 || ver > 4 {
		return 0
	}
	flags := hdr[5]
	tagSize := readSynchsafe32(hdr[6:10])
	if tagSize <= 0 {
		return 10
	}
	totalTagLen := int64(10 + tagSize)
	if offset+totalTagLen > fileSize {
		tagSize = int(fileSize - offset - 10)
		if tagSize <= 0 {
			return 0
		}
	}

	readSize := tagSize
	if readSize > maxTagReadBytes {
		readSize = maxTagReadBytes
	}
	buf := make([]byte, readSize)
	n, err := io.ReadFull(r, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return totalTagLen
	}
	buf = buf[:n]

	if (flags&0x80) != 0 && ver <= 3 {
		buf = undoUnsync(buf)
	}

	pos := 0
	// Skip ID3v2.3 / v2.4 extended header if present.
	if (flags&0x40) != 0 && len(buf) >= 4 {
		var extSize int
		if ver == 4 {
			extSize = readSynchsafe32(buf[:4])
			if extSize >= 4 && extSize <= len(buf) {
				pos = extSize
			}
		} else if ver == 3 {
			extSize = int(binary.BigEndian.Uint32(buf[:4]))
			if extSize >= 0 && extSize <= len(buf)-4 {
				pos = 4 + extSize
			}
		}
	}

	for frames := 0; frames < maxID3FrameCount && pos < len(buf); frames++ {
		if buf[pos] == 0 {
			break // padding
		}
		var frameID string
		var frameSize int
		var frameFlags uint16

		if ver == 2 {
			if pos+6 > len(buf) {
				break
			}
			frameID = string(buf[pos : pos+3])
			frameSize = (int(buf[pos+3]) << 16) | (int(buf[pos+4]) << 8) | int(buf[pos+5])
			pos += 6
		} else {
			if pos+10 > len(buf) {
				break
			}
			frameID = string(buf[pos : pos+4])
			if ver == 4 {
				frameSize = readSynchsafe32(buf[pos+4 : pos+8])
			} else {
				frameSize = int(binary.BigEndian.Uint32(buf[pos+4 : pos+8]))
			}
			frameFlags = binary.BigEndian.Uint16(buf[pos+8 : pos+10])
			pos += 10
		}

		if frameSize <= 0 || frameSize > maxFrameBytes || pos+frameSize > len(buf) {
			break
		}
		payload := buf[pos : pos+frameSize]
		pos += frameSize

		if ver == 4 && (frameFlags&0x0002) != 0 {
			payload = undoUnsync(payload)
		}

		applyID3Frame(frameID, ver, payload, meta)
	}

	return totalTagLen
}

func applyID3Frame(frameID string, ver byte, payload []byte, meta *TagMetadata) {
	switch frameID {
	case "TIT2", "TT2":
		if meta.Title == "" {
			meta.Title = decodeID3Text(payload)
		}
	case "TPE1", "TP1":
		if meta.Artist == "" {
			meta.Artist = decodeID3Text(payload)
		}
	case "TALB", "TAL":
		if meta.Album == "" {
			meta.Album = decodeID3Text(payload)
		}
	case "TCON", "TCO":
		if meta.Genre == "" {
			meta.Genre = normalizeID3Genre(decodeID3Text(payload))
		}
	case "TYER", "TDRC", "TYE":
		if meta.Year == 0 {
			meta.Year = parseYear(decodeID3Text(payload))
		}
	case "TBPM", "TBP":
		if meta.BPM == 0 {
			meta.BPM = parseBPM(decodeID3Text(payload))
		}
	case "TKEY", "TKE":
		if meta.KeyCamelot == "" {
			meta.KeyCamelot = NormalizeKeyToCamelot(decodeID3Text(payload))
		}
	case "APIC", "PIC":
		if len(meta.ArtData) == 0 {
			art, mime := parseID3Picture(ver, payload)
			if len(art) > 0 {
				meta.ArtData = art
				meta.ArtMIME = mime
			}
		}
	}
}

func parseID3Picture(ver byte, payload []byte) ([]byte, string) {
	if len(payload) < 5 {
		return nil, ""
	}
	enc := payload[0]
	idx := 1
	var mime string

	if ver == 2 {
		if idx+3 > len(payload) {
			return nil, ""
		}
		imgFmt := strings.ToUpper(string(payload[idx : idx+3]))
		idx += 3
		switch imgFmt {
		case "PNG":
			mime = "image/png"
		case "JPG":
			mime = "image/jpeg"
		default:
			mime = "image/" + strings.ToLower(imgFmt)
		}
	} else {
		end := bytes.IndexByte(payload[idx:], 0)
		if end < 0 {
			return nil, ""
		}
		mime = strings.ToLower(strings.TrimSpace(string(payload[idx : idx+end])))
		idx += end + 1
	}

	if idx >= len(payload) {
		return nil, ""
	}
	idx++ // skip picture type byte

	// Skip description (NUL-terminated according to encoding).
	if enc == 1 || enc == 2 {
		descFound := false
		for idx+1 < len(payload) {
			if payload[idx] == 0 && payload[idx+1] == 0 {
				idx += 2
				descFound = true
				break
			}
			idx += 2
		}
		if !descFound {
			return nil, ""
		}
	} else {
		end := bytes.IndexByte(payload[idx:], 0)
		if end < 0 {
			return nil, ""
		}
		idx += end + 1
	}

	if idx >= len(payload) {
		return nil, ""
	}
	img := payload[idx:]
	if len(img) == 0 {
		return nil, ""
	}
	if detected := sniffImageMIME(img); detected != "" {
		mime = detected
	}
	if mime == "" || mime == "image/jpg" {
		mime = "image/jpeg"
	}
	out := make([]byte, len(img))
	copy(out, img)
	return out, mime
}

func sniffImageMIME(data []byte) string {
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg"
	}
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}) {
		return "image/png"
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp"
	}
	return ""
}

func parseID3v1(r io.ReadSeeker, fileSize int64, meta *TagMetadata) bool {
	if fileSize < 128 {
		return false
	}
	if _, err := r.Seek(fileSize-128, io.SeekStart); err != nil {
		return false
	}
	var buf [128]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return false
	}
	if string(buf[:3]) != "TAG" {
		return false
	}
	clean := func(b []byte) string {
		b = bytes.TrimRight(b, "\x00 ")
		runes := make([]rune, len(b))
		for i, c := range b {
			runes[i] = rune(c)
		}
		return strings.TrimSpace(string(runes))
	}
	if meta.Title == "" {
		meta.Title = clean(buf[3:33])
	}
	if meta.Artist == "" {
		meta.Artist = clean(buf[33:63])
	}
	if meta.Album == "" {
		meta.Album = clean(buf[63:93])
	}
	if meta.Year == 0 {
		meta.Year = parseYear(clean(buf[93:97]))
	}
	if meta.Genre == "" {
		if g, ok := id3v1Genres[int(buf[127])]; ok {
			meta.Genre = g
		}
	}
	return true
}

var (
	mpeg1L3Bitrates = [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
	mpeg2L3Bitrates = [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}
	mpeg1L2Bitrates = [16]int{0, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384, 0}
	mpeg1L1Bitrates = [16]int{0, 32, 64, 96, 128, 160, 192, 224, 256, 288, 320, 352, 384, 416, 448, 0}
	mpeg2L1Bitrates = [16]int{0, 32, 48, 56, 64, 80, 96, 112, 128, 144, 160, 176, 192, 224, 256, 0}
	mpegSampleRates = [4][4]int{
		// ver 0: MPEG 2.5
		{11025, 12000, 8000, 0},
		// ver 1: reserved
		{0, 0, 0, 0},
		// ver 2: MPEG 2
		{22050, 24000, 16000, 0},
		// ver 3: MPEG 1
		{44100, 48000, 32000, 0},
	}
)

func parseMP3(r io.ReadSeeker, fileSize int64, meta *TagMetadata) {
	id3v2Size := parseID3v2At(r, 0, fileSize, meta)
	hasID3v1 := parseID3v1(r, fileSize, meta)

	var id3v1Size int64
	if hasID3v1 {
		id3v1Size = 128
	}

	audioStart := id3v2Size
	if audioStart > fileSize {
		audioStart = fileSize
	}
	if _, err := r.Seek(audioStart, io.SeekStart); err != nil {
		return
	}

	probeLen := int64(32 * 1024)
	if fileSize-audioStart < probeLen {
		probeLen = fileSize - audioStart
	}
	if probeLen < 4 {
		return
	}
	buf := make([]byte, probeLen)
	n, err := io.ReadFull(r, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return
	}
	buf = buf[:n]

	for i := 0; i+4 <= len(buf); i++ {
		if buf[i] != 0xFF || (buf[i+1]&0xE0) != 0xE0 {
			continue
		}
		h := binary.BigEndian.Uint32(buf[i : i+4])
		ver := int((h >> 19) & 0x03)
		layer := int((h >> 17) & 0x03)
		brIdx := int((h >> 12) & 0x0F)
		srIdx := int((h >> 10) & 0x03)
		pad := int((h >> 9) & 0x01)
		chanMode := int((h >> 6) & 0x03)

		if ver == 1 || layer == 0 || brIdx == 0 || brIdx == 15 || srIdx == 3 {
			continue
		}
		sr := mpegSampleRates[ver][srIdx]
		if sr == 0 {
			continue
		}
		var br int
		switch {
		case ver == 3 && layer == 3:
			br = mpeg1L1Bitrates[brIdx]
		case ver == 3 && layer == 2:
			br = mpeg1L2Bitrates[brIdx]
		case ver == 3 && layer == 1:
			br = mpeg1L3Bitrates[brIdx]
		case ver != 3 && layer == 3:
			br = mpeg2L1Bitrates[brIdx]
		case ver != 3 && (layer == 2 || layer == 1):
			br = mpeg2L3Bitrates[brIdx]
		}
		if br == 0 {
			continue
		}

		var samplesPerFrame int
		var frameSize int
		if layer == 3 { // Layer I
			samplesPerFrame = 384
			frameSize = ((12*br*1000)/sr + pad) * 4
		} else {
			if ver == 3 {
				samplesPerFrame = 1152
				frameSize = (144*br*1000)/sr + pad
			} else {
				if layer == 1 {
					samplesPerFrame = 576
					frameSize = (72*br*1000)/sr + pad
				} else {
					samplesPerFrame = 1152
					frameSize = (144*br*1000)/sr + pad
				}
			}
		}

		// Verify next frame header when inside probe buffer to reduce false sync hits.
		if frameSize >= 4 && i+frameSize+4 <= len(buf) {
			next := buf[i+frameSize : i+frameSize+2]
			if next[0] != 0xFF || (next[1]&0xE0) != 0xE0 {
				continue
			}
		}

		meta.SampleRate = sr
		meta.BitrateKbps = br

		// Check Xing / Info / VBRI VBR header for exact frame count.
		var sideInfoLen int
		if ver == 3 {
			if chanMode == 3 {
				sideInfoLen = 17
			} else {
				sideInfoLen = 32
			}
		} else {
			if chanMode == 3 {
				sideInfoLen = 9
			} else {
				sideInfoLen = 17
			}
		}

		audioBytes := fileSize - audioStart - id3v1Size
		if audioBytes < 0 {
			audioBytes = 0
		}

		xingOff := i + 4 + sideInfoLen
		if xingOff+12 <= len(buf) && (string(buf[xingOff:xingOff+4]) == "Xing" || string(buf[xingOff:xingOff+4]) == "Info") {
			xFlags := binary.BigEndian.Uint32(buf[xingOff+4 : xingOff+8])
			if (xFlags&0x01) != 0 && xingOff+12 <= len(buf) {
				frames := int64(binary.BigEndian.Uint32(buf[xingOff+8 : xingOff+12]))
				if frames > 0 {
					durMs := (frames * int64(samplesPerFrame) * 1000) / int64(sr)
					meta.DurationMs = int(durMs)
					if durMs > 0 && audioBytes > 0 {
						meta.BitrateKbps = int((audioBytes * 8) / durMs)
					}
					return
				}
			}
		}

		vbriOff := i + 4 + 32
		if vbriOff+18 <= len(buf) && string(buf[vbriOff:vbriOff+4]) == "VBRI" {
			frames := int64(binary.BigEndian.Uint32(buf[vbriOff+14 : vbriOff+18]))
			if frames > 0 {
				durMs := (frames * int64(samplesPerFrame) * 1000) / int64(sr)
				meta.DurationMs = int(durMs)
				if durMs > 0 && audioBytes > 0 {
					meta.BitrateKbps = int((audioBytes * 8) / durMs)
				}
				return
			}
		}

		if br > 0 && audioBytes > 0 {
			meta.DurationMs = int((audioBytes * 8) / int64(br))
		}
		return
	}
}

// --- MP4 / M4A / M4P ---

func parseMP4(r io.ReadSeeker, fileSize int64, meta *TagMetadata) {
	walkMP4Boxes(r, 0, fileSize, 0, meta)
}

func walkMP4Boxes(r io.ReadSeeker, start, end int64, depth int, meta *TagMetadata) {
	if depth > maxMP4AtomDepth || start >= end {
		return
	}
	pos := start
	for iter := 0; iter < maxBoxIterations && pos+8 <= end; iter++ {
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return
		}
		var hdr [8]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return
		}
		boxSize := int64(binary.BigEndian.Uint32(hdr[:4]))
		boxType := string(hdr[4:8])
		hdrLen := int64(8)

		if boxSize == 1 {
			if pos+16 > end {
				return
			}
			var ext [8]byte
			if _, err := io.ReadFull(r, ext[:]); err != nil {
				return
			}
			u := binary.BigEndian.Uint64(ext[:])
			if u > math.MaxInt64 {
				return
			}
			boxSize = int64(u)
			hdrLen = 16
		} else if boxSize == 0 {
			boxSize = end - pos
		}

		if boxSize < hdrLen || pos+boxSize > end {
			return
		}
		payloadStart := pos + hdrLen
		payloadEnd := pos + boxSize
		payloadLen := payloadEnd - payloadStart

		switch boxType {
		case "ftyp":
			if payloadLen >= 4 {
				brand := make([]byte, min64(payloadLen, 64))
				if _, err := r.Seek(payloadStart, io.SeekStart); err == nil {
					if _, err := io.ReadFull(r, brand); err == nil {
						if len(brand) >= 4 && string(brand[:4]) == "M4P " {
							meta.Format = catalog.FormatM4P
							meta.PlayableReason = catalog.PlayableDRMM4P
						}
					}
				}
			}
		case "drms", "sinf":
			meta.Format = catalog.FormatM4P
			meta.PlayableReason = catalog.PlayableDRMM4P
		case "moov", "udta", "trak", "mdia", "minf", "stbl", "ilst":
			walkMP4Boxes(r, payloadStart, payloadEnd, depth+1, meta)
		case "meta":
			if payloadLen >= 8 {
				// FullBox has 4-byte version/flags; probe whether children start at +4 or +0.
				var probe [8]byte
				if _, err := r.Seek(payloadStart, io.SeekStart); err == nil {
					if _, err := io.ReadFull(r, probe[:]); err == nil {
						if string(probe[4:8]) == "hdlr" || string(probe[4:8]) == "ilst" {
							walkMP4Boxes(r, payloadStart, payloadEnd, depth+1, meta)
						} else {
							walkMP4Boxes(r, payloadStart+4, payloadEnd, depth+1, meta)
						}
					}
				}
			}
		case "mvhd":
			parseMP4Mvhd(r, payloadStart, payloadLen, meta)
		case "stsd":
			parseMP4Stsd(r, payloadStart, payloadEnd, depth+1, meta)
		case "\xa9nam", "\xa9ART", "\xa9alb", "\xa9gen", "gnre", "\xa9day", "tmpo", "covr":
			parseMP4IlstItem(r, boxType, payloadStart, payloadEnd, meta)
		}

		pos = payloadEnd
	}
}

func parseMP4Mvhd(r io.ReadSeeker, start, length int64, meta *TagMetadata) {
	if length < 20 {
		return
	}
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return
	}
	buf := make([]byte, min64(length, 40))
	if _, err := io.ReadFull(r, buf); err != nil {
		return
	}
	ver := buf[0]
	if ver == 0 && len(buf) >= 20 {
		timescale := binary.BigEndian.Uint32(buf[12:16])
		duration := binary.BigEndian.Uint32(buf[16:20])
		if timescale > 0 && duration > 0 {
			meta.DurationMs = safeDurationMs(uint64(duration), uint64(timescale))
		}
	} else if ver == 1 && len(buf) >= 32 {
		timescale := binary.BigEndian.Uint32(buf[20:24])
		duration := binary.BigEndian.Uint64(buf[24:32])
		if timescale > 0 && duration > 0 {
			meta.DurationMs = safeDurationMs(duration, uint64(timescale))
		}
	}
}

func parseMP4Stsd(r io.ReadSeeker, start, end int64, depth int, meta *TagMetadata) {
	if end-start < 8 || depth > maxMP4AtomDepth {
		return
	}
	// stsd is a FullBox: 4 bytes version/flags + 4 bytes entry_count
	pos := start + 8
	for iter := 0; iter < 64 && pos+8 <= end; iter++ {
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return
		}
		var hdr [8]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return
		}
		entrySize := int64(binary.BigEndian.Uint32(hdr[:4]))
		entryType := string(hdr[4:8])
		if entrySize < 8 || pos+entrySize > end {
			return
		}
		if entryType == "drms" || entryType == "drmi" {
			meta.Format = catalog.FormatM4P
			meta.PlayableReason = catalog.PlayableDRMM4P
		}
		if entryType == "mp4a" || entryType == "drms" || entryType == "alac" {
			// AudioSampleEntry header is 28 bytes after the 8-byte box header (total 36 bytes).
			if entrySize >= 36 {
				var ase [28]byte
				if _, err := io.ReadFull(r, ase[:]); err == nil {
					sr := int(binary.BigEndian.Uint16(ase[24:26]))
					if sr > 0 && meta.SampleRate == 0 {
						meta.SampleRate = sr
					}
				}
				if entrySize > 36 {
					walkMP4Boxes(r, pos+36, pos+entrySize, depth+1, meta)
				}
			}
		}
		pos += entrySize
	}
}

func parseMP4IlstItem(r io.ReadSeeker, itemType string, start, end int64, meta *TagMetadata) {
	pos := start
	for iter := 0; iter < 16 && pos+8 <= end; iter++ {
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return
		}
		var hdr [8]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return
		}
		boxSize := int64(binary.BigEndian.Uint32(hdr[:4]))
		boxName := string(hdr[4:8])
		if boxSize < 16 || pos+boxSize > end {
			return
		}
		if boxName == "data" {
			dataLen := boxSize - 16
			if dataLen <= 0 || dataLen > maxFrameBytes {
				return
			}
			var metaHdr [8]byte
			if _, err := io.ReadFull(r, metaHdr[:]); err != nil {
				return
			}
			dataType := binary.BigEndian.Uint32(metaHdr[:4]) & 0x00FFFFFF
			payload := make([]byte, dataLen)
			if _, err := io.ReadFull(r, payload); err != nil {
				return
			}
			switch itemType {
			case "\xa9nam":
				if meta.Title == "" {
					meta.Title = strings.TrimSpace(string(payload))
				}
			case "\xa9ART":
				if meta.Artist == "" {
					meta.Artist = strings.TrimSpace(string(payload))
				}
			case "\xa9alb":
				if meta.Album == "" {
					meta.Album = strings.TrimSpace(string(payload))
				}
			case "\xa9gen":
				if meta.Genre == "" {
					meta.Genre = strings.TrimSpace(string(payload))
				}
			case "gnre":
				if meta.Genre == "" && len(payload) >= 2 {
					idx := int(binary.BigEndian.Uint16(payload[:2])) - 1
					if g, ok := id3v1Genres[idx]; ok {
						meta.Genre = g
					}
				}
			case "\xa9day":
				if meta.Year == 0 {
					meta.Year = parseYear(string(payload))
				}
			case "tmpo":
				if meta.BPM == 0 && len(payload) >= 2 {
					v := float64(binary.BigEndian.Uint16(payload[:2]))
					if v >= 20 && v <= 300 {
						meta.BPM = v
					}
				}
			case "covr":
				if len(meta.ArtData) == 0 && len(payload) > 0 {
					mime := sniffImageMIME(payload)
					if mime == "" {
						if dataType == 14 {
							mime = "image/png"
						} else {
							mime = "image/jpeg"
						}
					}
					meta.ArtData = payload
					meta.ArtMIME = mime
				}
			}
			return
		}
		pos += boxSize
	}
}

// --- FLAC ---

func parseFLAC(r io.ReadSeeker, fileSize int64, meta *TagMetadata) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return
	}
	var magic [4]byte
	if _, err := io.ReadFull(r, magic[:]); err != nil {
		return
	}
	var offset int64
	if string(magic[:]) == "ID3\x02" || string(magic[:]) == "ID3\x03" || string(magic[:]) == "ID3\x04" {
		offset = parseID3v2At(r, 0, fileSize, meta)
		if _, err := r.Seek(offset, io.SeekStart); err != nil {
			return
		}
		if _, err := io.ReadFull(r, magic[:]); err != nil {
			return
		}
	}
	if string(magic[:]) != "fLaC" {
		return
	}

	pos := offset + 4
	for iter := 0; iter < 128 && pos+4 <= fileSize; iter++ {
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return
		}
		var bh [4]byte
		if _, err := io.ReadFull(r, bh[:]); err != nil {
			return
		}
		isLast := (bh[0] & 0x80) != 0
		blockType := bh[0] & 0x7F
		blockLen := int64((int(bh[1]) << 16) | (int(bh[2]) << 8) | int(bh[3]))
		pos += 4
		if blockLen < 0 || pos+blockLen > fileSize {
			return
		}

		if blockLen <= maxFrameBytes {
			switch blockType {
			case 0: // STREAMINFO
				if blockLen >= 18 {
					si := make([]byte, 18)
					if _, err := io.ReadFull(r, si); err == nil {
						sr := (int(si[10]) << 12) | (int(si[11]) << 4) | (int(si[12]) >> 4)
						totalSamples := (uint64(si[13]&0x0F) << 32) |
							(uint64(si[14]) << 24) |
							(uint64(si[15]) << 16) |
							(uint64(si[16]) << 8) |
							uint64(si[17])
						if sr > 0 {
							meta.SampleRate = sr
							if totalSamples > 0 {
								durMs := (totalSamples * 1000) / uint64(sr)
								meta.DurationMs = int(durMs)
								if durMs > 0 {
									audioBytes := fileSize - (pos + blockLen)
									if audioBytes > 0 {
										meta.BitrateKbps = int((audioBytes * 8) / int64(durMs))
									}
								}
							}
						}
					}
				}
			case 4: // VORBIS_COMMENT
				buf := make([]byte, blockLen)
				if _, err := io.ReadFull(r, buf); err == nil {
					parseVorbisComments(buf, meta)
				}
			case 6: // PICTURE
				if len(meta.ArtData) == 0 {
					buf := make([]byte, blockLen)
					if _, err := io.ReadFull(r, buf); err == nil {
						if art, mime := parseFLACPicture(buf); len(art) > 0 {
							meta.ArtData = art
							meta.ArtMIME = mime
						}
					}
				}
			}
		}

		pos += blockLen
		if isLast {
			break
		}
	}
}

func parseVorbisComments(buf []byte, meta *TagMetadata) {
	if len(buf) < 8 {
		return
	}
	vendorLen := int(binary.LittleEndian.Uint32(buf[:4]))
	pos := 4
	if vendorLen < 0 || pos+vendorLen+4 > len(buf) {
		return
	}
	pos += vendorLen
	count := int(binary.LittleEndian.Uint32(buf[pos : pos+4]))
	pos += 4
	if count < 0 || count > 1024 {
		count = 1024
	}
	for i := 0; i < count && pos+4 <= len(buf); i++ {
		cLen := int(binary.LittleEndian.Uint32(buf[pos : pos+4]))
		pos += 4
		if cLen < 0 || pos+cLen > len(buf) {
			break
		}
		kv := string(buf[pos : pos+cLen])
		pos += cLen
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToUpper(strings.TrimSpace(kv[:eq]))
		v := strings.TrimSpace(kv[eq+1:])
		switch k {
		case "TITLE":
			if meta.Title == "" {
				meta.Title = v
			}
		case "ARTIST":
			if meta.Artist == "" {
				meta.Artist = v
			}
		case "ALBUM":
			if meta.Album == "" {
				meta.Album = v
			}
		case "GENRE":
			if meta.Genre == "" {
				meta.Genre = v
			}
		case "DATE", "YEAR":
			if meta.Year == 0 {
				meta.Year = parseYear(v)
			}
		case "BPM", "TEMPO":
			if meta.BPM == 0 {
				meta.BPM = parseBPM(v)
			}
		case "INITIALKEY", "KEY":
			if meta.KeyCamelot == "" {
				meta.KeyCamelot = NormalizeKeyToCamelot(v)
			}
		case "METADATA_BLOCK_PICTURE":
			if len(meta.ArtData) == 0 && len(v) <= maxFrameBytes*2 {
				if raw, err := base64.StdEncoding.DecodeString(v); err == nil {
					if art, mime := parseFLACPicture(raw); len(art) > 0 {
						meta.ArtData = art
						meta.ArtMIME = mime
					}
				}
			}
		}
	}
}

func parseFLACPicture(buf []byte) ([]byte, string) {
	if len(buf) < 32 {
		return nil, ""
	}
	pos := 4 // skip picture type
	mimeLen := int(binary.BigEndian.Uint32(buf[pos : pos+4]))
	pos += 4
	if mimeLen < 0 || pos+mimeLen+4 > len(buf) {
		return nil, ""
	}
	mime := strings.ToLower(strings.TrimSpace(string(buf[pos : pos+mimeLen])))
	pos += mimeLen

	descLen := int(binary.BigEndian.Uint32(buf[pos : pos+4]))
	pos += 4
	if descLen < 0 || pos+descLen+20 > len(buf) {
		return nil, ""
	}
	pos += descLen + 16 // skip width, height, depth, colors

	dataLen := int(binary.BigEndian.Uint32(buf[pos : pos+4]))
	pos += 4
	if dataLen <= 0 || dataLen > maxFrameBytes || pos+dataLen > len(buf) {
		return nil, ""
	}
	img := make([]byte, dataLen)
	copy(img, buf[pos:pos+dataLen])
	if detected := sniffImageMIME(img); detected != "" {
		mime = detected
	}
	if mime == "" {
		mime = "image/jpeg"
	}
	return img, mime
}

// --- OGG / OPUS ---

func parseOGG(r io.ReadSeeker, fileSize int64, meta *TagMetadata) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return
	}
	readLen := min64(fileSize, 512*1024)
	buf := make([]byte, readLen)
	n, err := io.ReadFull(r, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return
	}
	buf = buf[:n]

	var serial uint32
	var preSkip uint16
	isOpus := false
	pos := 0
	packetIdx := 0
	var packetBuf bytes.Buffer

	for page := 0; page < 64 && pos+27 <= len(buf); page++ {
		if string(buf[pos:pos+4]) != "OggS" {
			break
		}
		pageSerial := binary.LittleEndian.Uint32(buf[pos+14 : pos+18])
		numSegs := int(buf[pos+26])
		if pos+27+numSegs > len(buf) {
			break
		}
		segTable := buf[pos+27 : pos+27+numSegs]
		dataStart := pos + 27 + numSegs
		pageBodyLen := 0
		for _, s := range segTable {
			pageBodyLen += int(s)
		}
		if dataStart+pageBodyLen > len(buf) {
			break
		}
		if page == 0 {
			serial = pageSerial
		}

		bodyOff := dataStart
		for _, segLen := range segTable {
			l := int(segLen)
			if packetBuf.Len()+l <= maxFrameBytes {
				packetBuf.Write(buf[bodyOff : bodyOff+l])
			}
			bodyOff += l
			if l < 255 {
				pkt := packetBuf.Bytes()
				if packetIdx == 0 {
					if bytes.HasPrefix(pkt, []byte("\x01vorbis")) && len(pkt) >= 28 {
						meta.SampleRate = int(binary.LittleEndian.Uint32(pkt[12:16]))
						nomBr := int32(binary.LittleEndian.Uint32(pkt[20:24]))
						if nomBr > 0 {
							meta.BitrateKbps = int(nomBr) / 1000
						}
					} else if bytes.HasPrefix(pkt, []byte("OpusHead")) && len(pkt) >= 16 {
						isOpus = true
						meta.Format = catalog.FormatOPUS
						preSkip = binary.LittleEndian.Uint16(pkt[10:12])
						sr := int(binary.LittleEndian.Uint32(pkt[12:16]))
						if sr > 0 {
							meta.SampleRate = sr
						} else {
							meta.SampleRate = 48000
						}
					}
				} else if packetIdx == 1 {
					if bytes.HasPrefix(pkt, []byte("\x03vorbis")) {
						parseVorbisComments(pkt[7:], meta)
					} else if bytes.HasPrefix(pkt, []byte("OpusTags")) {
						parseVorbisComments(pkt[8:], meta)
					}
				}
				packetBuf.Reset()
				packetIdx++
				if packetIdx >= 2 {
					break
				}
			}
		}
		pos = dataStart + pageBodyLen
		if packetIdx >= 2 {
			break
		}
	}

	// Estimate duration from last OggS page granule position.
	tailLen := min64(fileSize, 64*1024)
	if tailLen < 27 {
		return
	}
	if _, err := r.Seek(fileSize-tailLen, io.SeekStart); err != nil {
		return
	}
	tail := make([]byte, tailLen)
	tn, err := io.ReadFull(r, tail)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return
	}
	tail = tail[:tn]

	var maxGranule uint64
	for idx := len(tail) - 27; idx >= 0; idx-- {
		if string(tail[idx:idx+4]) != "OggS" {
			continue
		}
		pageSerial := binary.LittleEndian.Uint32(tail[idx+14 : idx+18])
		if serial != 0 && pageSerial != serial {
			continue
		}
		granule := binary.LittleEndian.Uint64(tail[idx+6 : idx+14])
		if granule == ^uint64(0) || granule == 0 {
			continue
		}
		maxGranule = granule
		break
	}

	if maxGranule > 0 {
		rate := meta.SampleRate
		if isOpus {
			rate = 48000
			if maxGranule > uint64(preSkip) {
				maxGranule -= uint64(preSkip)
			}
		}
		if rate > 0 {
			durMs := safeDurationMs(maxGranule, uint64(rate))
			meta.DurationMs = durMs
			if durMs > 0 && meta.BitrateKbps == 0 {
				meta.BitrateKbps = int((fileSize * 8) / int64(durMs))
			}
		}
	}
}

// --- WAV (RIFF/WAVE) ---

func parseWAV(r io.ReadSeeker, fileSize int64, meta *TagMetadata) {
	if fileSize < 12 {
		return
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return
	}
	var hdr [12]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return
	}
	if string(hdr[:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" {
		return
	}

	var byteRate uint32
	var dataSize uint64
	pos := int64(12)
	for iter := 0; iter < maxBoxIterations && pos+8 <= fileSize; iter++ {
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			break
		}
		var ch [8]byte
		if _, err := io.ReadFull(r, ch[:]); err != nil {
			break
		}
		ckID := string(ch[:4])
		ckSize := int64(binary.LittleEndian.Uint32(ch[4:8]))
		payloadStart := pos + 8
		if ckSize < 0 || payloadStart+ckSize > fileSize {
			break
		}

		switch ckID {
		case "fmt ":
			if ckSize >= 16 {
				var fb [16]byte
				if _, err := io.ReadFull(r, fb[:]); err == nil {
					meta.SampleRate = int(binary.LittleEndian.Uint32(fb[4:8]))
					byteRate = binary.LittleEndian.Uint32(fb[8:12])
					if byteRate > 0 {
						meta.BitrateKbps = int(byteRate * 8 / 1000)
					}
				}
			}
		case "data":
			dataSize = uint64(ckSize)
		case "LIST":
			if ckSize >= 4 && ckSize <= maxFrameBytes {
				listBuf := make([]byte, ckSize)
				if _, err := io.ReadFull(r, listBuf); err == nil && string(listBuf[:4]) == "INFO" {
					parseRIFFInfo(listBuf[4:], meta)
				}
			}
		case "id3 ", "ID3 ":
			parseID3v2At(r, payloadStart, payloadStart+ckSize, meta)
		}

		padded := ckSize + (ckSize & 1)
		pos = payloadStart + padded
	}

	if byteRate > 0 && dataSize > 0 {
		meta.DurationMs = safeDurationMs(dataSize, uint64(byteRate))
	}
}

func parseRIFFInfo(buf []byte, meta *TagMetadata) {
	pos := 0
	for iter := 0; iter < 64 && pos+8 <= len(buf); iter++ {
		id := string(buf[pos : pos+4])
		sz := int(binary.LittleEndian.Uint32(buf[pos+4 : pos+8]))
		pos += 8
		if sz < 0 || pos+sz > len(buf) {
			break
		}
		val := strings.TrimSpace(string(bytes.TrimRight(buf[pos:pos+sz], "\x00 ")))
		switch id {
		case "INAM":
			if meta.Title == "" {
				meta.Title = val
			}
		case "IART":
			if meta.Artist == "" {
				meta.Artist = val
			}
		case "IPRD":
			if meta.Album == "" {
				meta.Album = val
			}
		case "IGNR":
			if meta.Genre == "" {
				meta.Genre = val
			}
		case "ICRD":
			if meta.Year == 0 {
				meta.Year = parseYear(val)
			}
		}
		pos += sz + (sz & 1)
	}
}

// --- AIFF (FORM/AIFF) ---

func parseAIFF(r io.ReadSeeker, fileSize int64, meta *TagMetadata) {
	if fileSize < 12 {
		return
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return
	}
	var hdr [12]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return
	}
	if string(hdr[:4]) != "FORM" || (string(hdr[8:12]) != "AIFF" && string(hdr[8:12]) != "AIFC") {
		return
	}

	pos := int64(12)
	for iter := 0; iter < maxBoxIterations && pos+8 <= fileSize; iter++ {
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			break
		}
		var ch [8]byte
		if _, err := io.ReadFull(r, ch[:]); err != nil {
			break
		}
		ckID := string(ch[:4])
		ckSize := int64(binary.BigEndian.Uint32(ch[4:8]))
		payloadStart := pos + 8
		if ckSize < 0 || payloadStart+ckSize > fileSize {
			break
		}

		switch ckID {
		case "COMM":
			if ckSize >= 18 {
				var cb [18]byte
				if _, err := io.ReadFull(r, cb[:]); err == nil {
					channels := int(binary.BigEndian.Uint16(cb[:2]))
					numFrames := binary.BigEndian.Uint32(cb[2:6])
					sampleBits := int(binary.BigEndian.Uint16(cb[6:8]))
					sr := parseIEEE80Extended(cb[8:18])
					if sr > 0 {
						meta.SampleRate = sr
						if numFrames > 0 {
							meta.DurationMs = int((uint64(numFrames) * 1000) / uint64(sr))
						}
						if channels > 0 && sampleBits > 0 {
							meta.BitrateKbps = (sr * channels * sampleBits) / 1000
						}
					}
				}
			}
		case "NAME", "AUTH":
			if ckSize > 0 && ckSize <= 4096 {
				b := make([]byte, ckSize)
				if _, err := io.ReadFull(r, b); err == nil {
					val := strings.TrimSpace(string(bytes.TrimRight(b, "\x00")))
					if ckID == "NAME" && meta.Title == "" {
						meta.Title = val
					} else if ckID == "AUTH" && meta.Artist == "" {
						meta.Artist = val
					}
				}
			}
		case "ID3 ":
			parseID3v2At(r, payloadStart, payloadStart+ckSize, meta)
		}

		pos = payloadStart + ckSize + (ckSize & 1)
	}
}

func parseIEEE80Extended(b []byte) int {
	if len(b) < 10 {
		return 0
	}
	exp := int(binary.BigEndian.Uint16(b[:2]) & 0x7FFF)
	if exp == 0 || exp == 0x7FFF {
		return 0
	}
	mant := binary.BigEndian.Uint64(b[2:10])
	val := float64(mant) * math.Exp2(float64(exp-16383-63))
	if math.IsNaN(val) || math.IsInf(val, 0) || val <= 0 || val > 384000 {
		return 0
	}
	return int(math.Round(val))
}

// --- AAC (ADTS) ---

var adtsSampleRates = [16]int{
	96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050,
	16000, 12000, 11025, 8000, 7350, 0, 0, 0,
}

func parseAAC(r io.ReadSeeker, fileSize int64, meta *TagMetadata) {
	id3Size := parseID3v2At(r, 0, fileSize, meta)
	if _, err := r.Seek(id3Size, io.SeekStart); err != nil {
		return
	}
	var hdr [7]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return
	}
	if hdr[0] == 0xFF && (hdr[1]&0xF6) == 0xF0 {
		srIdx := (hdr[2] >> 2) & 0x0F
		if sr := adtsSampleRates[srIdx]; sr > 0 {
			meta.SampleRate = sr
		}
	}
}

// --- WMA / ASF ---

var (
	asfHeaderMagic    = []byte{0x30, 0x26, 0xB2, 0x75, 0x8E, 0x66, 0xCF, 0x11}
	asfFilePropsGUID  = []byte{0xA1, 0xDC, 0xAB, 0x8C, 0x47, 0xA9, 0xCF, 0x11, 0x8E, 0xE4, 0x00, 0xC0, 0x0C, 0x20, 0x53, 0x65}
	asfContentDesc    = []byte{0x33, 0x26, 0xB2, 0x75, 0x8E, 0x66, 0xCF, 0x11, 0xA6, 0xD9, 0x00, 0xAA, 0x00, 0x62, 0xCE, 0x6C}
	asfExtContentDesc = []byte{0x40, 0xA4, 0xD0, 0xD2, 0x07, 0xE3, 0xD2, 0x11, 0x97, 0xF0, 0x00, 0xA0, 0xC9, 0x5E, 0xA8, 0x50}
)

func parseWMA(r io.ReadSeeker, fileSize int64, meta *TagMetadata) {
	if fileSize < 30 {
		return
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return
	}
	var top [30]byte
	if _, err := io.ReadFull(r, top[:]); err != nil {
		return
	}
	if !bytes.Equal(top[:8], asfHeaderMagic) {
		return
	}
	hdrSize := binary.LittleEndian.Uint64(top[16:24])
	numObjs := binary.LittleEndian.Uint32(top[24:28])
	if fileSize < 0 || hdrSize < 30 || hdrSize > uint64(fileSize) || numObjs > 1024 {
		return
	}
	pos := int64(30)
	for i := uint32(0); i < numObjs && pos+24 <= int64(hdrSize); i++ {
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			break
		}
		var oh [24]byte
		if _, err := io.ReadFull(r, oh[:]); err != nil {
			break
		}
		objSize := binary.LittleEndian.Uint64(oh[16:24])
		if objSize < 24 || objSize > math.MaxInt64 || objSize > hdrSize || int64(objSize) > int64(hdrSize)-pos {
			break
		}
		bodyLen := int64(objSize) - 24
		if bodyLen > 0 && bodyLen <= maxFrameBytes {
			if bytes.Equal(oh[:16], asfFilePropsGUID) && bodyLen >= 80 {
				b := make([]byte, 80)
				if _, err := io.ReadFull(r, b); err == nil {
					playDur100ns := binary.LittleEndian.Uint64(b[40:48])
					prerollMs := binary.LittleEndian.Uint64(b[56:64])
					maxBr := binary.LittleEndian.Uint32(b[76:80])
					if prerollMs <= math.MaxUint64/10000 && playDur100ns > prerollMs*10000 {
						durMs := (playDur100ns / 10000) - prerollMs
						if durMs > math.MaxInt32 {
							durMs = 0
						}
						meta.DurationMs = int(durMs)
					}
					if maxBr > 0 {
						meta.BitrateKbps = int(maxBr / 1000)
					}
				}
			} else if bytes.Equal(oh[:16], asfContentDesc) && bodyLen >= 10 {
				b := make([]byte, bodyLen)
				if _, err := io.ReadFull(r, b); err == nil {
					tLen := int(binary.LittleEndian.Uint16(b[0:2]))
					aLen := int(binary.LittleEndian.Uint16(b[2:4]))
					off := 10
					if off+tLen <= len(b) && meta.Title == "" {
						meta.Title = decodeUTF16(b[off:off+tLen], true)
					}
					off += tLen
					if off+aLen <= len(b) && meta.Artist == "" {
						meta.Artist = decodeUTF16(b[off:off+aLen], true)
					}
				}
			} else if bytes.Equal(oh[:16], asfExtContentDesc) && bodyLen >= 2 {
				b := make([]byte, bodyLen)
				if _, err := io.ReadFull(r, b); err == nil {
					cnt := int(binary.LittleEndian.Uint16(b[0:2]))
					off := 2
					for j := 0; j < cnt && off+4 <= len(b); j++ {
						nLen := int(binary.LittleEndian.Uint16(b[off : off+2]))
						off += 2
						if off+nLen+4 > len(b) {
							break
						}
						name := decodeUTF16(b[off:off+nLen], true)
						off += nLen
						vType := binary.LittleEndian.Uint16(b[off : off+2])
						vLen := int(binary.LittleEndian.Uint16(b[off+2 : off+4]))
						off += 4
						if off+vLen > len(b) {
							break
						}
						if vType == 0 {
							val := decodeUTF16(b[off:off+vLen], true)
							switch name {
							case "WM/AlbumTitle":
								if meta.Album == "" {
									meta.Album = val
								}
							case "WM/Genre":
								if meta.Genre == "" {
									meta.Genre = val
								}
							case "WM/Year":
								if meta.Year == 0 {
									meta.Year = parseYear(val)
								}
							case "WM/BeatsPerMinute":
								if meta.BPM == 0 {
									meta.BPM = parseBPM(val)
								}
							}
						}
						off += vLen
					}
				}
			}
		}
		pos += int64(objSize)
	}
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// safeDurationMs converts units/rate to milliseconds without uint64 multiplication overflow
// or negative int truncation (caps unrealistic corrupt values to 0).
func safeDurationMs(units, rate uint64) int {
	if rate == 0 || units == 0 {
		return 0
	}
	q := units / rate
	r := units % rate
	if q > math.MaxInt32/1000 {
		return 0
	}
	ms := q*1000 + (r*1000)/rate
	if ms > math.MaxInt32 {
		return 0
	}
	return int(ms)
}
