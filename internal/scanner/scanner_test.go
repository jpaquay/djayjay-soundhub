package scanner

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
)

// --- Minimal valid audio fixture builders ---

func buildMP3Fixture() []byte {
	var buf bytes.Buffer

	// ID3v2.3 frames: TIT2 (UTF-8 / UTF-16), TPE1, TALB, TCON, TYER, TBPM, TKEY, APIC
	var frames bytes.Buffer
	writeID3v23Text := func(id string, enc byte, payload []byte) {
		frames.WriteString(id)
		var sz [4]byte
		binary.BigEndian.PutUint32(sz[:], uint32(1+len(payload)))
		frames.Write(sz[:])
		frames.Write([]byte{0, 0})
		frames.WriteByte(enc)
		frames.Write(payload)
	}
	// UTF-16 LE with BOM for TIT2
	titleUTF16 := []byte{0xFF, 0xFE, 'S', 0, 'u', 0, 'n', 0, 'r', 0, 'i', 0, 's', 0, 'e', 0}
	writeID3v23Text("TIT2", 1, titleUTF16)
	writeID3v23Text("TPE1", 0, []byte("DJ Lumen"))
	writeID3v23Text("TALB", 3, []byte("Dawn Session"))
	writeID3v23Text("TCON", 0, []byte("(35)House"))
	writeID3v23Text("TYER", 0, []byte("2025"))
	writeID3v23Text("TBPM", 0, []byte("126.5"))
	writeID3v23Text("TKEY", 0, []byte("Am"))

	// APIC PNG (minimal 8-byte PNG signature + IHDR stub)
	pngStub := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R'}
	var apic bytes.Buffer
	apic.WriteByte(0) // ISO-8859-1
	apic.WriteString("image/png")
	apic.WriteByte(0)
	apic.WriteByte(3) // cover front
	apic.WriteByte(0) // empty description
	apic.Write(pngStub)
	frames.WriteString("APIC")
	var apicSz [4]byte
	binary.BigEndian.PutUint32(apicSz[:], uint32(apic.Len()))
	frames.Write(apicSz[:])
	frames.Write([]byte{0, 0})
	frames.Write(apic.Bytes())

	// ID3v2.3 header with synchsafe size
	fBytes := frames.Bytes()
	buf.WriteString("ID3")
	buf.Write([]byte{3, 0, 0})
	sz := len(fBytes)
	buf.Write([]byte{
		byte((sz >> 21) & 0x7F),
		byte((sz >> 14) & 0x7F),
		byte((sz >> 7) & 0x7F),
		byte(sz & 0x7F),
	})
	buf.Write(fBytes)

	// Two MPEG-1 Layer III 128 kbps 44100 Hz stereo frames (417 bytes each) with Xing header.
	frame := make([]byte, 417)
	// Sync 0xFFFB (MPEG1=3, Layer3=1, no CRC=1), 0x90 (128kbps idx=9, 44100Hz idx=0), 0x00 (stereo)
	frame[0] = 0xFF
	frame[1] = 0xFB
	frame[2] = 0x90
	frame[3] = 0x00
	// Xing header at offset 4 + 32 = 36
	copy(frame[36:40], "Xing")
	binary.BigEndian.PutUint32(frame[40:44], 0x01) // frames flag
	binary.BigEndian.PutUint32(frame[44:48], 100)  // 100 frames (~2.612s)
	buf.Write(frame)
	buf.Write(frame[:4]) // second frame sync for verification
	buf.Write(make([]byte, 413))

	return buf.Bytes()
}

func buildWAVFixture() []byte {
	// 1 second of 44100 Hz mono 16-bit PCM = 88200 bytes (use small data + byteRate math)
	// 44100 Hz, 16-bit mono -> byteRate = 88200; 8820 bytes = 100 ms.
	dataChunk := make([]byte, 8820)

	var info bytes.Buffer
	info.WriteString("INFO")
	writeInfo := func(id, val string) {
		info.WriteString(id)
		var l [4]byte
		binary.LittleEndian.PutUint32(l[:], uint32(len(val)+1))
		info.Write(l[:])
		info.WriteString(val)
		info.WriteByte(0)
		if (len(val)+1)%2 == 1 {
			info.WriteByte(0)
		}
	}
	writeInfo("INAM", "Analog Pulse")
	writeInfo("IART", "Modular Lab")
	writeInfo("IPRD", "Voltages")
	writeInfo("IGNR", "Electro")
	writeInfo("ICRD", "2024")

	var body bytes.Buffer
	// fmt chunk
	body.WriteString("fmt ")
	var fmtSz [4]byte
	binary.LittleEndian.PutUint32(fmtSz[:], 16)
	body.Write(fmtSz[:])
	var fmtData [16]byte
	binary.LittleEndian.PutUint16(fmtData[0:2], 1)     // PCM
	binary.LittleEndian.PutUint16(fmtData[2:4], 1)     // mono
	binary.LittleEndian.PutUint32(fmtData[4:8], 44100) // sample rate
	binary.LittleEndian.PutUint32(fmtData[8:12], 88200)
	binary.LittleEndian.PutUint16(fmtData[12:14], 2)
	binary.LittleEndian.PutUint16(fmtData[14:16], 16)
	body.Write(fmtData[:])

	// data chunk
	body.WriteString("data")
	var dSz [4]byte
	binary.LittleEndian.PutUint32(dSz[:], uint32(len(dataChunk)))
	body.Write(dSz[:])
	body.Write(dataChunk)

	// LIST chunk
	body.WriteString("LIST")
	var lSz [4]byte
	binary.LittleEndian.PutUint32(lSz[:], uint32(info.Len()))
	body.Write(lSz[:])
	body.Write(info.Bytes())

	var out bytes.Buffer
	out.WriteString("RIFF")
	var riffSz [4]byte
	binary.LittleEndian.PutUint32(riffSz[:], uint32(4+body.Len()))
	out.Write(riffSz[:])
	out.WriteString("WAVE")
	out.Write(body.Bytes())
	return out.Bytes()
}

func buildFLACFixture() []byte {
	var out bytes.Buffer
	out.WriteString("fLaC")

	// STREAMINFO (34 bytes, non-last)
	si := make([]byte, 34)
	// Sample rate 48000 (0x0BB80) in 20 bits at si[10..12]
	sr := uint32(48000)
	si[10] = byte(sr >> 12)
	si[11] = byte(sr >> 4)
	si[12] = byte((sr&0x0F)<<4) | 0x02 // 2 channels (1+1)
	// Total samples = 96000 (2 seconds) in 36 bits at si[13..17]
	totalSamples := uint64(96000)
	si[13] = byte((totalSamples >> 32) & 0x0F)
	si[14] = byte(totalSamples >> 24)
	si[15] = byte(totalSamples >> 16)
	si[16] = byte(totalSamples >> 8)
	si[17] = byte(totalSamples)
	out.Write([]byte{0x00, 0, 0, 34}) // type 0, not last
	out.Write(si)

	// VORBIS_COMMENT (type 4, last)
	var vc bytes.Buffer
	vendor := "djayjay-test"
	var l [4]byte
	binary.LittleEndian.PutUint32(l[:], uint32(len(vendor)))
	vc.Write(l[:])
	vc.WriteString(vendor)
	comments := []string{
		"TITLE=Crystal Sub",
		"ARTIST=Deep North",
		"ALBUM=Ice Shelf",
		"GENRE=Techno",
		"DATE=2023",
		"BPM=130",
		"INITIALKEY=10A",
	}
	binary.LittleEndian.PutUint32(l[:], uint32(len(comments)))
	vc.Write(l[:])
	for _, c := range comments {
		binary.LittleEndian.PutUint32(l[:], uint32(len(c)))
		vc.Write(l[:])
		vc.WriteString(c)
	}
	vcLen := vc.Len()
	out.Write([]byte{0x84, byte(vcLen >> 16), byte(vcLen >> 8), byte(vcLen)})
	out.Write(vc.Bytes())
	return out.Bytes()
}

func buildOGGFixture() []byte {
	var out bytes.Buffer
	writePage := func(serial uint32, seq uint32, granule uint64, pkt []byte) {
		out.WriteString("OggS")
		out.WriteByte(0) // version
		out.WriteByte(0) // flags
		var g [8]byte
		binary.LittleEndian.PutUint64(g[:], granule)
		out.Write(g[:])
		var s [4]byte
		binary.LittleEndian.PutUint32(s[:], serial)
		out.Write(s[:])
		binary.LittleEndian.PutUint32(s[:], seq)
		out.Write(s[:])
		out.Write([]byte{0, 0, 0, 0}) // CRC placeholder
		out.WriteByte(1)              // 1 segment
		out.WriteByte(byte(len(pkt)))
		out.Write(pkt)
	}

	// Packet 0: vorbis identification
	var idPkt [30]byte
	idPkt[0] = 1
	copy(idPkt[1:7], "vorbis")
	binary.LittleEndian.PutUint32(idPkt[12:16], 44100)
	binary.LittleEndian.PutUint32(idPkt[20:24], 192000)
	writePage(1, 0, 0, idPkt[:])

	// Packet 1: vorbis comment
	var vc bytes.Buffer
	vc.WriteByte(3)
	vc.WriteString("vorbis")
	var l [4]byte
	binary.LittleEndian.PutUint32(l[:], 4)
	vc.Write(l[:])
	vc.WriteString("test")
	binary.LittleEndian.PutUint32(l[:], 3)
	vc.Write(l[:])
	for _, c := range []string{"TITLE=Forest Mist", "ARTIST=OggBot", "BPM=124"} {
		binary.LittleEndian.PutUint32(l[:], uint32(len(c)))
		vc.Write(l[:])
		vc.WriteString(c)
	}
	writePage(1, 1, 88200, vc.Bytes()) // 2 seconds at 44100 Hz
	return out.Bytes()
}

func buildM4AFixture(withDRM bool) []byte {
	box := func(typ string, payload []byte) []byte {
		var b bytes.Buffer
		var sz [4]byte
		binary.BigEndian.PutUint32(sz[:], uint32(8+len(payload)))
		b.Write(sz[:])
		b.WriteString(typ)
		b.Write(payload)
		return b.Bytes()
	}

	ftyp := box("ftyp", []byte("M4A \x00\x00\x00\x00M4A mp42"))

	// mvhd v0: timescale 1000, duration 3500 -> 3500ms
	mvhdPayload := make([]byte, 24)
	binary.BigEndian.PutUint32(mvhdPayload[12:16], 1000)
	binary.BigEndian.PutUint32(mvhdPayload[16:20], 3500)
	mvhd := box("mvhd", mvhdPayload)

	dataAtom := func(typ uint32, val []byte) []byte {
		var p bytes.Buffer
		var hdr [8]byte
		binary.BigEndian.PutUint32(hdr[0:4], typ)
		p.Write(hdr[:])
		p.Write(val)
		return box("data", p.Bytes())
	}

	var tmpoVal [2]byte
	binary.BigEndian.PutUint16(tmpoVal[:], 128)
	ilst := box("ilst", bytes.Join([][]byte{
		box("\xa9nam", dataAtom(1, []byte("Midnight Orbit"))),
		box("\xa9ART", dataAtom(1, []byte("Neon Tide"))),
		box("\xa9alb", dataAtom(1, []byte("Starlight"))),
		box("\xa9gen", dataAtom(1, []byte("Synthwave"))),
		box("\xa9day", dataAtom(1, []byte("2025-01-10"))),
		box("tmpo", dataAtom(21, tmpoVal[:])),
		box("covr", dataAtom(13, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10})),
	}, nil))

	var metaPayload bytes.Buffer
	metaPayload.Write([]byte{0, 0, 0, 0}) // FullBox version+flags
	metaPayload.Write(ilst)
	udta := box("udta", box("meta", metaPayload.Bytes()))

	var moovChildren bytes.Buffer
	moovChildren.Write(mvhd)
	moovChildren.Write(udta)
	if withDRM {
		moovChildren.Write(box("sinf", []byte("drm-protected")))
	}
	moov := box("moov", moovChildren.Bytes())

	return append(ftyp, moov...)
}

func TestParseAudioFixtures(t *testing.T) {
	t.Run("MP3", func(t *testing.T) {
		m, err := ParseAudioBytes(buildMP3Fixture(), "track.mp3")
		if err != nil {
			t.Fatalf("ParseAudioBytes MP3: %v", err)
		}
		if m.Format != catalog.FormatMP3 || m.PlayableReason != catalog.PlayableNative {
			t.Fatalf("unexpected format: %s/%s", m.Format, m.PlayableReason)
		}
		if m.Title != "Sunrise" || m.Artist != "DJ Lumen" || m.Album != "Dawn Session" ||
			m.Genre != "House" || m.Year != 2025 || m.BPM != 126.5 || m.KeyCamelot != "8A" {
			t.Fatalf("unexpected MP3 tags: %+v", m)
		}
		if m.SampleRate != 44100 || m.DurationMs <= 0 || len(m.ArtData) == 0 || m.ArtMIME != "image/png" {
			t.Fatalf("unexpected MP3 technical/art: sr=%d dur=%d artLen=%d mime=%s", m.SampleRate, m.DurationMs, len(m.ArtData), m.ArtMIME)
		}
	})

	t.Run("WAV", func(t *testing.T) {
		m, err := ParseAudioBytes(buildWAVFixture(), "pulse.wav")
		if err != nil {
			t.Fatalf("ParseAudioBytes WAV: %v", err)
		}
		if m.Format != catalog.FormatWAV || m.PlayableReason != catalog.PlayableNative ||
			m.SampleRate != 44100 || m.DurationMs != 100 || m.Title != "Analog Pulse" || m.Artist != "Modular Lab" || m.Year != 2024 {
			t.Fatalf("unexpected WAV metadata: %+v", m)
		}
	})

	t.Run("FLAC", func(t *testing.T) {
		m, err := ParseAudioBytes(buildFLACFixture(), "sub.flac")
		if err != nil {
			t.Fatalf("ParseAudioBytes FLAC: %v", err)
		}
		if m.Format != catalog.FormatFLAC || m.PlayableReason != catalog.PlayableNative ||
			m.SampleRate != 48000 || m.DurationMs != 2000 || m.Title != "Crystal Sub" || m.Artist != "Deep North" || m.BPM != 130 || m.KeyCamelot != "10A" {
			t.Fatalf("unexpected FLAC metadata: %+v", m)
		}
	})

	t.Run("OGG", func(t *testing.T) {
		m, err := ParseAudioBytes(buildOGGFixture(), "mist.ogg")
		if err != nil {
			t.Fatalf("ParseAudioBytes OGG: %v", err)
		}
		if m.Format != catalog.FormatOGG || m.PlayableReason != catalog.PlayableTranscode ||
			m.SampleRate != 44100 || m.DurationMs != 2000 || m.Title != "Forest Mist" || m.Artist != "OggBot" || m.BPM != 124 {
			t.Fatalf("unexpected OGG metadata: %+v", m)
		}
	})

	t.Run("M4A_and_DRM", func(t *testing.T) {
		m, err := ParseAudioBytes(buildM4AFixture(false), "orbit.m4a")
		if err != nil {
			t.Fatalf("ParseAudioBytes M4A: %v", err)
		}
		if m.Format != catalog.FormatM4A || m.PlayableReason != catalog.PlayableNative ||
			m.Title != "Midnight Orbit" || m.Artist != "Neon Tide" || m.BPM != 128 || m.DurationMs != 3500 || m.Year != 2025 || len(m.ArtData) == 0 {
			t.Fatalf("unexpected M4A metadata: %+v", m)
		}

		drm, err := ParseAudioBytes(buildM4AFixture(true), "orbit.m4a")
		if err != nil {
			t.Fatalf("ParseAudioBytes DRM M4A: %v", err)
		}
		if drm.Format != catalog.FormatM4P || drm.PlayableReason != catalog.PlayableDRMM4P {
			t.Fatalf("expected M4P DRM detection, got %s/%s", drm.Format, drm.PlayableReason)
		}
	})
}

func FuzzParseAudioTags(f *testing.F) {
	f.Add(buildMP3Fixture(), "seed.mp3")
	f.Add(buildWAVFixture(), "seed.wav")
	f.Add(buildFLACFixture(), "seed.flac")
	f.Add(buildOGGFixture(), "seed.ogg")
	f.Add(buildM4AFixture(false), "seed.m4a")
	f.Add(buildM4AFixture(true), "seed.m4p")
	f.Add([]byte("ID3\x04\x00\x00\x7f\x7f\x7f\x7f"), "corrupt.mp3")
	f.Add([]byte("FORM\x00\x00\x00\x10AIFFCOMM\xff\xff\xff\xff"), "corrupt.aiff")
	f.Add([]byte("ftypM4A \x00\x00\x00\x30mvhd\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x01\xff\xff\xff\xff\xff\xff\xff\xff"), "overflow.m4a")
	f.Add([]byte("OggS\x00\x00\xfe\xff\xff\xff\xff\xff\xff\xff\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x01\x1c\x01vorbis\x00\x00\x00\x00\x02\x44\xac\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"), "overflow.ogg")
	f.Add([]byte{0x30, 0x26, 0xB2, 0x75, 0x8E, 0x66, 0xCF, 0x11, 0, 0, 0, 0, 0, 0, 0, 0, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 1, 0, 0, 0, 0, 0}, "overflow.wma")
	f.Add([]byte("ID3\x03\x00\x00\x00\x00\x00\x16APIC\x00\x00\x00\x0c\x00\x00\x01image/png\x00\x03"), "bad_apic.mp3")

	f.Fuzz(func(t *testing.T, data []byte, name string) {
		if len(data) > 512*1024 {
			return
		}
		meta, _ := ParseAudioBytes(data, name)
		if meta.DurationMs < 0 {
			t.Fatalf("negative DurationMs=%d for name=%q len=%d", meta.DurationMs, name, len(data))
		}
	})
}

func TestScanDirsIncrementalSymlinkEscapeAndPrune(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	outsideDir := filepath.Join(tmp, "outside")
	artDir := filepath.Join(tmp, "art")
	if err := os.MkdirAll(filepath.Join(musicDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mp3Path := filepath.Join(musicDir, "sub", "sunrise.mp3")
	wavPath := filepath.Join(musicDir, "pulse.wav")
	m4pPath := filepath.Join(musicDir, "locked.m4p")
	secretOutside := filepath.Join(outsideDir, "escape.mp3")

	if err := os.WriteFile(mp3Path, buildMP3Fixture(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wavPath, buildWAVFixture(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m4pPath, buildM4AFixture(true), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretOutside, buildMP3Fixture(), 0o644); err != nil {
		t.Fatal(err)
	}
	// Symlink escaping musicDir must be ignored!
	_ = os.Symlink(secretOutside, filepath.Join(musicDir, "escaped_link.mp3"))

	store, err := catalog.Open(filepath.Join(tmp, "catalog.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	var progressCalls int
	rep1, err := ScanDirs(ctx, []string{musicDir}, artDir, store, func(scanned, added, skipped int) {
		progressCalls++
	})
	if err != nil {
		t.Fatalf("ScanDirs 1: %v", err)
	}
	if rep1.Added != 3 || rep1.Scanned != 3 || rep1.Skipped != 0 || rep1.Errors != 0 {
		t.Fatalf("unexpected ScanDirs 1 report: %+v", rep1)
	}
	if progressCalls == 0 {
		t.Fatal("expected onProgress to be invoked")
	}

	// Verify escaped symlink was NOT indexed, and art file was written atomically.
	res, err := store.Search(ctx, catalog.SearchOpts{Limit: 10})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if res.Total != 3 {
		t.Fatalf("expected 3 tracks (escaped symlink excluded), got %d", res.Total)
	}
	var sunrise catalog.Track
	for _, tr := range res.Tracks {
		if tr.Path == "sub/sunrise.mp3" {
			sunrise = tr
		}
		if tr.Path == "escaped_link.mp3" {
			t.Fatal("symlink escaping root should never be indexed")
		}
	}
	if sunrise.ArtHash == "" {
		t.Fatal("expected extracted ArtHash on MP3 track")
	}
	if _, err := os.Stat(filepath.Join(artDir, sunrise.ArtHash+".png")); err != nil {
		t.Fatalf("expected art file at artDir/%s.png: %v", sunrise.ArtHash, err)
	}

	// Second scan with unchanged mtime+size must skip all 3.
	rep2, err := ScanDirs(ctx, []string{musicDir}, artDir, store, nil)
	if err != nil {
		t.Fatalf("ScanDirs 2: %v", err)
	}
	if rep2.Skipped != 3 || rep2.Added != 0 || rep2.Pruned != 0 {
		t.Fatalf("expected incremental skip of 3 tracks, got %+v", rep2)
	}

	// Remove wavPath and rescan: Pruned must equal 1.
	if err := os.Remove(wavPath); err != nil {
		t.Fatal(err)
	}
	rep3, err := ScanDirs(ctx, []string{musicDir}, artDir, store, nil)
	if err != nil {
		t.Fatalf("ScanDirs 3: %v", err)
	}
	if rep3.Pruned != 1 || rep3.Skipped != 2 {
		t.Fatalf("expected pruned=1, skipped=2, got %+v", rep3)
	}
}

func TestParseAudioOverflowAndMalformedAPIC(t *testing.T) {
	// 1. MP4 mvhd v1 with uint64 max duration must not overflow to negative DurationMs.
	mvhd := make([]byte, 32)
	mvhd[0] = 1 // version 1
	binary.BigEndian.PutUint32(mvhd[20:24], 1)
	binary.BigEndian.PutUint64(mvhd[24:32], ^uint64(0))
	var mp4 bytes.Buffer
	writeBox := func(typ string, payload []byte) {
		var sz [4]byte
		binary.BigEndian.PutUint32(sz[:], uint32(8+len(payload)))
		mp4.Write(sz[:])
		mp4.WriteString(typ)
		mp4.Write(payload)
	}
	writeBox("ftyp", []byte("M4A \x00\x00\x00\x00M4A "))
	var moov bytes.Buffer
	var mSz [4]byte
	binary.BigEndian.PutUint32(mSz[:], uint32(8+len(mvhd)))
	moov.Write(mSz[:])
	moov.WriteString("mvhd")
	moov.Write(mvhd)
	writeBox("moov", moov.Bytes())
	metaMP4, err := ParseAudioBytes(mp4.Bytes(), "huge.m4a")
	if err != nil || metaMP4.DurationMs != 0 {
		t.Fatalf("expected safe DurationMs=0 on overflow mvhd, got %d (err=%v)", metaMP4.DurationMs, err)
	}

	// 2. OGG with huge granule position must not overflow to negative DurationMs.
	var ogg bytes.Buffer
	writeOgg := func(granule uint64, pkt []byte) {
		ogg.WriteString("OggS")
		ogg.Write([]byte{0, 0})
		var g [8]byte
		binary.LittleEndian.PutUint64(g[:], granule)
		ogg.Write(g[:])
		ogg.Write([]byte{1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, byte(len(pkt))})
		ogg.Write(pkt)
	}
	var idPkt [28]byte
	idPkt[0] = 1
	copy(idPkt[1:7], "vorbis")
	binary.LittleEndian.PutUint32(idPkt[12:16], 44100)
	writeOgg(^uint64(1), idPkt[:])
	metaOGG, err := ParseAudioBytes(ogg.Bytes(), "huge.ogg")
	if err != nil || metaOGG.DurationMs != 0 {
		t.Fatalf("expected safe DurationMs=0 on overflow OGG granule, got %d (err=%v)", metaOGG.DurationMs, err)
	}

	// 3. UTF-16 APIC missing double-NUL description terminator must return empty art.
	art, mime := parseID3Picture(3, []byte{1, 'i', 'm', 'a', 'g', 'e', '/', 'p', 'n', 'g', 0, 3, 'A', 0, 'B'})
	if len(art) != 0 || mime != "" {
		t.Fatalf("expected empty art for unterminated UTF-16 APIC description, got len=%d mime=%q", len(art), mime)
	}

	// 4. safeDurationMs direct check.
	if got := safeDurationMs(^uint64(0), 1); got != 0 {
		t.Fatalf("safeDurationMs overflow = %d, want 0", got)
	}
	if got := safeDurationMs(88200, 44100); got != 2000 {
		t.Fatalf("safeDurationMs(88200, 44100) = %d, want 2000", got)
	}
}
