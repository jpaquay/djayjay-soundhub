package catalog

import "errors"

// MaxPeaksBytes caps stored waveform peak blobs at 256 KiB per track.
const MaxPeaksBytes = 256 * 1024

// ErrNotFound is returned when a requested track, analysis, peaks, or crate record does not exist.
var ErrNotFound = errors.New("catalog: not found")

// Track represents a cataloged audio file merged with its DJ analysis metadata.
type Track struct {
	ID                 int64   `json:"id"`
	Path               string  `json:"path"`
	Source             string  `json:"source"`
	Title              string  `json:"title"`
	Artist             string  `json:"artist"`
	Album              string  `json:"album"`
	Genre              string  `json:"genre"`
	Year               int     `json:"year"`
	DurationMs         int     `json:"duration_ms"`
	BitrateKbps        int     `json:"bitrate_kbps"`
	SampleRate         int     `json:"sample_rate"`
	Format             string  `json:"format"`
	PlayableReason     string  `json:"playable_reason"`
	FileSize           int64   `json:"file_size"`
	MtimeUnix          int64   `json:"mtime_unix"`
	ArtHash            string  `json:"art_hash"`
	BPM                float64 `json:"bpm"`
	KeyCamelot         string  `json:"key_camelot"`
	KeyConfidence      float64 `json:"key_confidence"`
	LUFS               float64 `json:"lufs_integrated"`
	ReplayGainDB       float64 `json:"replay_gain_db"`
	CuePointsJSON      string  `json:"cue_points_json"`
	MixInMs            int     `json:"mix_in_ms"`
	MixOutMs           int     `json:"mix_out_ms"`
	AnalysisProvenance string  `json:"analysis_provenance"`
	HarmonicScore      float64 `json:"harmonic_score,omitempty"`
}

// SearchOpts specifies filters, pagination, and sorting for Store.Search.
type SearchOpts struct {
	Query      string
	Limit      int
	Offset     int
	BPMMin     float64
	BPMMax     float64
	KeyCamelot string
	HarmonicOf string
	Format     string
	CrateID    int64
	Sort       string
}

// SearchResult holds a paginated search response with timing telemetry.
type SearchResult struct {
	Tracks    []Track `json:"tracks"`
	Total     int     `json:"total"`
	ElapsedMs float64 `json:"elapsed_ms"`
}

// LibraryStats summarizes track counts, playability breakdown, and storage footprint.
type LibraryStats struct {
	TotalTracks    int            `json:"total_tracks"`
	PlayableNative int            `json:"playable_native"`
	NeedsTranscode int            `json:"needs_transcode"`
	BlockedDRM     int            `json:"blocked_drm"`
	AnalyzedTracks int            `json:"analyzed_tracks"`
	TotalBytes     int64          `json:"total_bytes"`
	Formats        map[string]int `json:"formats"`
}

// Analysis holds DJ analysis metadata (BPM, Camelot key, loudness, cues, mix points) for a track.
type Analysis struct {
	TrackID       int64   `json:"track_id"`
	BPM           float64 `json:"bpm"`
	KeyCamelot    string  `json:"key_camelot"`
	KeyConfidence float64 `json:"key_confidence"`
	LUFS          float64 `json:"lufs_integrated"`
	ReplayGainDB  float64 `json:"replay_gain_db"`
	CuePointsJSON string  `json:"cue_points_json"`
	MixInMs       int     `json:"mix_in_ms"`
	MixOutMs      int     `json:"mix_out_ms"`
	Provenance    string  `json:"provenance"`
	UpdatedAt     int64   `json:"updated_at"`
}

// Peaks holds compact waveform peak data for a track (capped at MaxPeaksBytes).
type Peaks struct {
	TrackID    int64   `json:"track_id"`
	SampleRate int     `json:"sample_rate"`
	BinsPerSec float64 `json:"bins_per_sec"`
	DurationMs int     `json:"duration_ms"`
	Peaks      []byte  `json:"peaks"`
	UpdatedAt  int64   `json:"updated_at"`
}

// Crate is a user-owned ordered playlist of track IDs.
type Crate struct {
	ID        int64   `json:"id"`
	Owner     string  `json:"owner"`
	Name      string  `json:"name"`
	TrackIDs  []int64 `json:"track_ids"`
	CreatedAt int64   `json:"created_at"`
	UpdatedAt int64   `json:"updated_at"`
}

// TrackSig captures minimal file stat metadata for incremental scanner skip checks.
type TrackSig struct {
	ID        int64
	FileSize  int64
	MtimeUnix int64
	ArtHash   string
}
