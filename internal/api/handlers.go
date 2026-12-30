package api

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/auth"
	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/media"
	"github.com/jpaquay/djayjay-soundhub/internal/outputs"
	"github.com/jpaquay/djayjay-soundhub/internal/security"
	"github.com/jpaquay/djayjay-soundhub/internal/setplanner"
	"github.com/jpaquay/djayjay-soundhub/internal/stream"
)

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"status":                "ok",
		"mode":                  s.cfg.Mode,
		"stream_server_enabled": s.cfg.StreamListenAddr != "",
		"asset_version":         s.static.BootVersion(),
		"uptime_s":              int64(time.Since(s.startedAt).Seconds()),
	})
}

func (s *Server) handleSecurityTxt(w http.ResponseWriter, r *http.Request) {
	base := strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/")
	if base == "" {
		base = "https://djay.netdev.be"
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(
		w,
		"Contact: mailto:security@netdev.be\nCanonical: %s/.well-known/security.txt\nPolicy: https://github.com/jpaquay/djayjay-soundhub/blob/main/SECURITY.md\nExpires: 2027-12-31T23:59:59Z\n",
		base,
	)
}

func (s *Server) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	var caps media.ProviderCaps
	if s.provider != nil {
		caps = s.provider.Capabilities()
	}
	sseClients := 0
	if s.bus != nil {
		sseClients = s.bus.ClientCount()
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	streamPortEnabled := s.cfg.StreamListenAddr != ""

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"version":             "2.0",
		"mode":                s.cfg.Mode,
		"asset_version":       s.static.BootVersion(),
		"profile_backend":     s.profileBackend(),
		"allow_public_demo":   s.cfg.AllowPublicDemo,
		"allow_lan_playback":  s.cfg.AllowLANPlayback && s.cfg.Mode != "cloud",
		"local_library":       caps.Local,
		"gcs_library":         caps.GCS,
		"sftp_library":        caps.SFTP,
		"transcode_available": caps.Transcode,
		"media":               caps,
		"audio_plane": map[string]any{
			"stream_server_enabled":  streamPortEnabled,
			"stream_base_configured": strings.TrimSpace(s.cfg.StreamPublicBaseURL) != "",
			"native_formats":         []string{"MP3", "M4A", "MP4", "AAC", "WAV", "FLAC"},
			"transcode_formats":      []string{"WMA", "OGG", "OPUS", "AIFF"},
			"drm_blocked_formats":    []string{"M4P"},
		},
		"outputs": map[string]any{
			"sonos_available":  s.sonos != nil && s.sonos.Available(),
			"cast_available":   s.cast != nil && s.cast.Available(),
			"router_available": s.router != nil,
			"relay_available":  s.relay != nil,
			"stream_ready":     streamPortEnabled && strings.TrimSpace(s.cfg.StreamPublicBaseURL) != "",
		},
		"sources": s.sources.Capabilities(),
		"sse": map[string]any{
			"max_clients":    16,
			"active_clients": sseClients,
			"events":         []string{"status", "scan", "outputs", "relay", "cache", "error"},
		},
		"security": map[string]any{
			"auth_mode":          s.auth.Mode(),
			"allow_public_demo":  s.cfg.AllowPublicDemo,
			"allow_lan_playback": s.cfg.AllowLANPlayback && s.cfg.Mode != "cloud",
			"csp_strict":         true,
		},
		"principal": p,
	})
}

func (s *Server) statusPayload(ctx context.Context) map[string]any {
	stats, _ := s.store.Stats(ctx)
	s.scanMu.Lock()
	lastScan := s.lastScan
	s.scanMu.Unlock()

	var cacheStats *media.CacheStats
	if s.cache != nil {
		cs := s.cache.Stats()
		cacheStats = &cs
	}
	var relayStatus *stream.RelayStatus
	if s.relay != nil {
		rs := s.relay.Status()
		relayStatus = &rs
	}
	sseClients := 0
	if s.bus != nil {
		sseClients = s.bus.ClientCount()
	}

	return map[string]any{
		"ok":              true,
		"mode":            s.cfg.Mode,
		"profile_backend": s.profileBackend(),
		"scanning":        s.scanning.Load(),
		"last_scan":       lastScan,
		"library":         stats,
		"cache":           cacheStats,
		"relay":           relayStatus,
		"sse_clients":     sseClients,
		"uptime_s":        int64(time.Since(s.startedAt).Seconds()),
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.statusPayload(r.Context()))
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if s.bus == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "event bus unavailable")
		return
	}
	snap := map[string]any{
		"status": s.statusPayload(r.Context()),
	}
	if s.router != nil {
		snap["outputs"] = s.router.GetState()
	}
	if s.relay != nil {
		snap["relay"] = s.relay.Status()
	}
	s.bus.ServeSSE(w, r, snap)
}

func (s *Server) handleListTracks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	opts := catalog.SearchOpts{
		Query:      strings.TrimSpace(q.Get("q")),
		Limit:      parseIntQuery(q.Get("limit"), 50),
		Offset:     parseIntQuery(q.Get("offset"), 0),
		BPMMin:     parseFloatQuery(q.Get("bpm_min"), 0),
		BPMMax:     parseFloatQuery(q.Get("bpm_max"), 0),
		KeyCamelot: strings.TrimSpace(q.Get("key")),
		HarmonicOf: strings.TrimSpace(q.Get("harmonic_of")),
		Format:     strings.TrimSpace(q.Get("format")),
		CrateID:    int64(parseIntQuery(q.Get("crate_id"), 0)),
		Sort:       strings.TrimSpace(q.Get("sort")),
	}
	res, err := s.store.Search(r.Context(), opts)
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"tracks":     res.Tracks,
		"total":      res.Total,
		"elapsed_ms": res.ElapsedMs,
	})
}

func (s *Server) handleGetTrack(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		security.WriteJSONError(w, http.StatusBadRequest, "invalid track id")
		return
	}
	track, err := s.store.GetTrack(r.Context(), id)
	if errors.Is(err, catalog.ErrNotFound) {
		security.WriteJSONError(w, http.StatusNotFound, "track not found")
		return
	}
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"track": track,
	})
}

func (s *Server) handleTrackStreamInfo(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		security.WriteJSONError(w, http.StatusBadRequest, "invalid track id")
		return
	}
	track, err := s.store.GetTrack(r.Context(), id)
	if errors.Is(err, catalog.ErrNotFound) {
		security.WriteJSONError(w, http.StatusNotFound, "track not found")
		return
	}
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 180))
		return
	}

	playable := track.PlayableReason != "drm_m4p" && track.PlayableReason != "unsupported"
	reqTranscode := track.PlayableReason == "transcode" || track.PlayableReason == "transcode_mp3"
	var audioURL any
	if playable {
		tc := "0"
		if reqTranscode {
			tc = "1"
		}
		audioURL = fmt.Sprintf("./api/audio/%d?transcode=%s", track.ID, tc)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"track":                 track,
		"playable":              playable,
		"requires_transcode":    reqTranscode,
		"audio_url":             audioURL,
		"stream_port_available": s.tokens != nil && s.cfg.StreamListenAddr != "",
	})
}

func (s *Server) handleAudio(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		security.WriteJSONError(w, http.StatusBadRequest, "invalid track id")
		return
	}
	track, err := s.store.GetTrack(r.Context(), id)
	if errors.Is(err, catalog.ErrNotFound) {
		security.WriteJSONError(w, http.StatusNotFound, "track not found")
		return
	}
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 180))
		return
	}

	if s.provider == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "media provider unavailable")
		return
	}

	transcode := r.URL.Query().Get("transcode") == "1" || strings.EqualFold(r.URL.Query().Get("transcode"), "true")
	obj, err := s.provider.Resolve(r.Context(), *track, transcode)
	if err != nil {
		switch {
		case errors.Is(err, media.ErrDRMBlocked):
			security.WriteJSONError(w, http.StatusUnprocessableEntity, "DRM-protected M4P track cannot be streamed")
		case errors.Is(err, media.ErrUnsupported):
			security.WriteJSONError(w, http.StatusUnprocessableEntity, "unsupported audio format")
		case errors.Is(err, media.ErrNotFound):
			security.WriteJSONError(w, http.StatusNotFound, "audio file not found")
		case errors.Is(err, media.ErrDiskFull):
			security.WriteJSONError(w, http.StatusInsufficientStorage, "cache disk space exhausted")
		case errors.Is(err, media.ErrTranscodeUnavailable):
			security.WriteJSONError(w, http.StatusBadGateway, "transcoder unavailable")
		default:
			security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 180))
		}
		return
	}

	rc, err := obj.Open(r.Context())
	if err != nil {
		security.WriteJSONError(w, http.StatusNotFound, "audio file unreadable")
		return
	}
	defer func() { _ = rc.Close() }()

	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", obj.ContentType)
	w.Header().Set("Cache-Control", "private, no-store")
	if obj.ETag != "" {
		w.Header().Set("ETag", obj.ETag)
	}
	name := obj.Path
	if name == "" {
		name = fmt.Sprintf("%d.%s", track.ID, obj.Ext)
	}
	stream.ServeMediaContent(w, r, name, obj.ModTime, rc)
}

func (s *Server) handleArt(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		security.WriteJSONError(w, http.StatusBadRequest, "invalid track id")
		return
	}
	track, err := s.store.GetTrack(r.Context(), id)
	if errors.Is(err, catalog.ErrNotFound) || err != nil || track.ArtHash == "" || s.provider == nil {
		security.WriteJSONError(w, http.StatusNotFound, "album art not available")
		return
	}
	data, contentType, err := s.provider.ReadArt(r.Context(), track.ArtHash)
	if err != nil {
		security.WriteJSONError(w, http.StatusNotFound, "album art not available")
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data)
}

func (s *Server) handleLibraryScan(w http.ResponseWriter, r *http.Request) {
	syncMode := r.URL.Query().Get("sync") == "1" || strings.EqualFold(r.URL.Query().Get("sync"), "true")
	if syncMode {
		report, err := s.TriggerScan(r.Context())
		if err != nil {
			status := http.StatusInternalServerError
			if strings.Contains(err.Error(), "already in progress") {
				status = http.StatusConflict
			}
			security.WriteJSONError(w, status, security.SanitizeError(err, 180))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "report": report})
		return
	}

	if s.scanning.Load() {
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "scanning": true})
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		_, _ = s.TriggerScan(ctx)
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "scanning": true})
}

func crateOwnerFromRequest(r *http.Request) string {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || p == nil || p.AuthMethod == "none" {
		return ""
	}
	if p.AuthMethod == "demo" {
		return "demo"
	}
	if p.Email != "" {
		return p.Email
	}
	return p.Subject
}

func (s *Server) handleListCrates(w http.ResponseWriter, r *http.Request) {
	crates, err := s.store.ListCrates(r.Context(), crateOwnerFromRequest(r))
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"crates": crates,
	})
}

func (s *Server) handleGetCrate(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		security.WriteJSONError(w, http.StatusBadRequest, "invalid crate id")
		return
	}
	crates, err := s.store.ListCrates(r.Context(), crateOwnerFromRequest(r))
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 180))
		return
	}
	for _, c := range crates {
		if c.ID == id {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "crate": c})
			return
		}
	}
	security.WriteJSONError(w, http.StatusNotFound, "crate not found")
}

func (s *Server) handleSaveCrate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID       int64   `json:"id"`
		Name     string  `json:"name"`
		TrackIDs []int64 `json:"track_ids"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	if pathIDStr := r.PathValue("id"); pathIDStr != "" {
		pid, err := strconv.ParseInt(pathIDStr, 10, 64)
		if err != nil || pid <= 0 {
			security.WriteJSONError(w, http.StatusBadRequest, "invalid crate id")
			return
		}
		body.ID = pid
	}

	c := catalog.Crate{
		ID:       body.ID,
		Owner:    crateOwnerFromRequest(r),
		Name:     body.Name,
		TrackIDs: body.TrackIDs,
	}
	id, err := s.store.SaveCrate(r.Context(), c)
	if errors.Is(err, catalog.ErrNotFound) {
		security.WriteJSONError(w, http.StatusNotFound, "crate not found")
		return
	}
	if err != nil {
		security.WriteJSONError(w, http.StatusBadRequest, security.SanitizeError(err, 180))
		return
	}
	c.ID = id
	status := http.StatusOK
	if body.ID <= 0 {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{"ok": true, "id": id, "crate": c})
}

func (s *Server) handleDeleteCrate(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		security.WriteJSONError(w, http.StatusBadRequest, "invalid crate id")
		return
	}
	err := s.store.DeleteCrate(r.Context(), id, crateOwnerFromRequest(r))
	if errors.Is(err, catalog.ErrNotFound) {
		security.WriteJSONError(w, http.StatusNotFound, "crate not found")
		return
	}
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted_id": id})
}

func (s *Server) handleGetAnalysis(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		security.WriteJSONError(w, http.StatusBadRequest, "invalid track id")
		return
	}
	a, err := s.store.GetAnalysis(r.Context(), id)
	if errors.Is(err, catalog.ErrNotFound) {
		security.WriteJSONError(w, http.StatusNotFound, "analysis not found")
		return
	}
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"track_id":        a.TrackID,
		"bpm":             a.BPM,
		"key_camelot":     a.KeyCamelot,
		"key_confidence":  a.KeyConfidence,
		"lufs_integrated": a.LUFS,
		"replay_gain_db":  a.ReplayGainDB,
		"cue_points_json": a.CuePointsJSON,
		"mix_in_ms":       a.MixInMs,
		"mix_out_ms":      a.MixOutMs,
		"provenance":      a.Provenance,
		"updated_at":      a.UpdatedAt,
	})
}

func (s *Server) handlePutAnalysis(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		security.WriteJSONError(w, http.StatusBadRequest, "invalid track id")
		return
	}
	var body struct {
		BPM           float64 `json:"bpm"`
		KeyCamelot    string  `json:"key_camelot"`
		KeyConfidence float64 `json:"key_confidence"`
		LUFS          float64 `json:"lufs_integrated"`
		ReplayGainDB  float64 `json:"replay_gain_db"`
		CuePointsJSON string  `json:"cue_points_json"`
		MixInMs       int     `json:"mix_in_ms"`
		MixOutMs      int     `json:"mix_out_ms"`
		Provenance    string  `json:"provenance"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	a := catalog.Analysis{
		TrackID:       id,
		BPM:           body.BPM,
		KeyCamelot:    body.KeyCamelot,
		KeyConfidence: body.KeyConfidence,
		LUFS:          body.LUFS,
		ReplayGainDB:  body.ReplayGainDB,
		CuePointsJSON: body.CuePointsJSON,
		MixInMs:       body.MixInMs,
		MixOutMs:      body.MixOutMs,
		Provenance:    body.Provenance,
	}
	err := s.store.PutAnalysis(r.Context(), a)
	if errors.Is(err, catalog.ErrNotFound) {
		security.WriteJSONError(w, http.StatusNotFound, "track not found")
		return
	}
	if err != nil {
		security.WriteJSONError(w, http.StatusBadRequest, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "track_id": id})
}

func (s *Server) handleGetPeaks(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		security.WriteJSONError(w, http.StatusBadRequest, "invalid track id")
		return
	}
	p, err := s.store.GetPeaks(r.Context(), id)
	if errors.Is(err, catalog.ErrNotFound) {
		security.WriteJSONError(w, http.StatusNotFound, "peaks not found")
		return
	}
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 180))
		return
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	if strings.Contains(accept, "application/octet-stream") || r.URL.Query().Get("format") == "bin" {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.Header().Set("X-Peaks-Sample-Rate", strconv.Itoa(p.SampleRate))
		w.Header().Set("X-Peaks-Bins-Per-Sec", fmt.Sprintf("%.2f", p.BinsPerSec))
		w.Header().Set("X-Peaks-Duration-Ms", strconv.Itoa(p.DurationMs))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(p.Peaks)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"track_id":     p.TrackID,
		"sample_rate":  p.SampleRate,
		"bins_per_sec": p.BinsPerSec,
		"duration_ms":  p.DurationMs,
		"byte_len":     len(p.Peaks),
		"peaks_b64":    base64.StdEncoding.EncodeToString(p.Peaks),
		"updated_at":   p.UpdatedAt,
	})
}

func (s *Server) handlePutPeaks(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		security.WriteJSONError(w, http.StatusBadRequest, "invalid track id")
		return
	}
	ctype := strings.ToLower(strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]))
	var p catalog.Peaks
	p.TrackID = id

	if ctype == "application/octet-stream" {
		r.Body = http.MaxBytesReader(w, r.Body, catalog.MaxPeaksBytes+1)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				security.WriteJSONError(w, http.StatusRequestEntityTooLarge, "peaks blob too large")
				return
			}
			security.WriteJSONError(w, http.StatusBadRequest, "failed to read peaks body")
			return
		}
		p.Peaks = raw
		q := r.URL.Query()
		p.SampleRate = parseIntQuery(q.Get("sample_rate"), 44100)
		p.BinsPerSec = parseFloatQuery(q.Get("bins_per_sec"), 100.0)
		p.DurationMs = parseIntQuery(q.Get("duration_ms"), 0)
	} else {
		var body struct {
			PeaksB64   string  `json:"peaks_b64"`
			SampleRate int     `json:"sample_rate"`
			BinsPerSec float64 `json:"bins_per_sec"`
			DurationMs int     `json:"duration_ms"`
		}
		if !readJSONBody(w, r, &body) {
			return
		}
		blob, err := base64.StdEncoding.DecodeString(body.PeaksB64)
		if err != nil || len(blob) == 0 {
			security.WriteJSONError(w, http.StatusBadRequest, "invalid peaks_b64")
			return
		}
		p.Peaks = blob
		p.SampleRate = body.SampleRate
		p.BinsPerSec = body.BinsPerSec
		p.DurationMs = body.DurationMs
	}

	err := s.store.PutPeaks(r.Context(), p)
	if errors.Is(err, catalog.ErrNotFound) {
		security.WriteJSONError(w, http.StatusNotFound, "track not found")
		return
	}
	if err != nil {
		security.WriteJSONError(w, http.StatusBadRequest, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "track_id": id, "byte_len": len(p.Peaks)})
}

func (s *Server) handleSetPlan(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CrateID          int64   `json:"crate_id"`
		TrackIDs         []int64 `json:"track_ids"`
		Query            string  `json:"query"`
		SeedTrackID      int64   `json:"seed_track_id"`
		Arc              string  `json:"arc"`
		ArcMode          string  `json:"arc_mode"`
		MaxTracks        int     `json:"max_tracks"`
		TargetBPM        float64 `json:"target_bpm"`
		ExcludeTranscode bool    `json:"exclude_transcode"`
		AllowTranscode   *bool   `json:"allow_transcode"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	arc := strings.TrimSpace(body.Arc)
	if arc == "" {
		arc = strings.TrimSpace(body.ArcMode)
	}
	if arc == "auto" {
		arc = setplanner.ArcHarmonic
	}
	excludeTC := body.ExcludeTranscode
	if body.AllowTranscode != nil && !*body.AllowTranscode {
		excludeTC = true
	}

	req := setplanner.SetPlanRequest{
		CrateID:          body.CrateID,
		TrackIDs:         body.TrackIDs,
		Query:            body.Query,
		SeedTrackID:      body.SeedTrackID,
		Arc:              arc,
		MaxTracks:        body.MaxTracks,
		TargetBPM:        body.TargetBPM,
		ExcludeTranscode: excludeTC,
	}
	plan, err := setplanner.PlanSet(r.Context(), s.store, req)
	if err != nil {
		security.WriteJSONError(w, http.StatusBadRequest, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"arc":         plan.Arc,
		"tracks":      plan.Tracks,
		"transitions": plan.Transitions,
		"skipped":     plan.Skipped,
		"avg_score":   plan.AvgScore,
	})
}

func (s *Server) handleGetOutputs(w http.ResponseWriter, r *http.Request) {
	if s.router == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"active_family": "browser",
			"active_mode":   "browser",
			"sonos_rooms":   []any{},
			"cast_devices":  []any{},
		})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		outputs.RouterState
		OK bool `json:"ok"`
	}{
		RouterState: s.router.GetState(),
		OK:          true,
	})
}

func (s *Server) handleOutputsSelect(w http.ResponseWriter, r *http.Request) {
	if s.router == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "output router unavailable")
		return
	}
	var req outputs.SelectRequest
	if !readJSONBody(w, r, &req) {
		return
	}
	state, err := s.router.Select(r.Context(), req)
	if err != nil {
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, outputs.ErrInvalidOutputFamily),
			errors.Is(err, outputs.ErrInvalidOutputMode),
			errors.Is(err, outputs.ErrTargetRequired):
			status = http.StatusBadRequest
		case errors.Is(err, media.ErrDRMBlocked):
			status = http.StatusUnprocessableEntity
		case errors.Is(err, media.ErrNotFound):
			status = http.StatusNotFound
		case errors.Is(err, outputs.ErrSonosUnavailable),
			errors.Is(err, outputs.ErrCastUnavailable):
			status = http.StatusServiceUnavailable
		case errors.Is(err, outputs.ErrTransitionSuperseded):
			status = http.StatusConflict
		}
		security.WriteJSONError(w, status, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, struct {
		outputs.RouterState
		OK bool `json:"ok"`
	}{RouterState: state, OK: true})
}

func (s *Server) handleOutputsStop(w http.ResponseWriter, r *http.Request) {
	if s.router == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "output router unavailable")
		return
	}
	var body struct {
		Family string `json:"family"`
		Panic  bool   `json:"panic"`
	}
	if r.ContentLength != 0 {
		if !readJSONBody(w, r, &body) {
			return
		}
	}
	state, err := s.router.Stop(r.Context(), body.Family, body.Panic)
	if err != nil {
		security.WriteJSONError(w, http.StatusBadGateway, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, struct {
		outputs.RouterState
		OK bool `json:"ok"`
	}{RouterState: state, OK: true})
}

func (s *Server) handleOutputsVolume(w http.ResponseWriter, r *http.Request) {
	if s.router == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "output router unavailable")
		return
	}
	var body struct {
		TargetID  string `json:"target_id"`
		VolumePct *int   `json:"volume_pct"`
		Volume    *int   `json:"volume"`
		Muted     *bool  `json:"muted"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	vol := body.VolumePct
	if vol == nil {
		vol = body.Volume
	}
	state, err := s.router.SetVolume(r.Context(), body.TargetID, vol, body.Muted)
	if err != nil {
		security.WriteJSONError(w, http.StatusBadGateway, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, struct {
		outputs.RouterState
		OK bool `json:"ok"`
	}{RouterState: state, OK: true})
}

func (s *Server) handleOutputsSonosGroup(w http.ResponseWriter, r *http.Request) {
	if s.router == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "output router unavailable")
		return
	}
	var body struct {
		Action        string `json:"action"`
		CoordinatorID string `json:"coordinator_id"`
		MemberID      string `json:"member_id"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	state, err := s.router.SonosGroup(r.Context(), body.Action, body.CoordinatorID, body.MemberID)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, outputs.ErrSonosUnavailable) {
			status = http.StatusServiceUnavailable
		}
		security.WriteJSONError(w, status, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, struct {
		outputs.RouterState
		OK bool `json:"ok"`
	}{RouterState: state, OK: true})
}

func (s *Server) handleOutputsCastRescan(w http.ResponseWriter, r *http.Request) {
	if s.router == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "output router unavailable")
		return
	}
	state, err := s.router.CastRescan(r.Context())
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, outputs.ErrCastUnavailable) {
			status = http.StatusServiceUnavailable
		}
		security.WriteJSONError(w, status, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, struct {
		outputs.RouterState
		OK bool `json:"ok"`
	}{RouterState: state, OK: true})
}

func (s *Server) handleOutputsCastWake(w http.ResponseWriter, r *http.Request) {
	if s.router == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "output router unavailable")
		return
	}
	var body struct {
		TargetID string `json:"target_id"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	state, err := s.router.CastWake(r.Context(), body.TargetID)
	if err != nil {
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, outputs.ErrTargetRequired):
			status = http.StatusBadRequest
		case errors.Is(err, outputs.ErrCastUnavailable):
			status = http.StatusServiceUnavailable
		case errors.Is(err, outputs.ErrCastSSRFBlocked):
			status = http.StatusForbidden
		}
		security.WriteJSONError(w, status, security.SanitizeError(err, 180))
		return
	}
	writeJSON(w, http.StatusOK, struct {
		outputs.RouterState
		OK bool `json:"ok"`
	}{RouterState: state, OK: true})
}

func (s *Server) handleCreateStreamToken(w http.ResponseWriter, r *http.Request) {
	if s.tokens == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "stream token store unavailable")
		return
	}
	var body struct {
		TargetID   string `json:"target_id"`
		Kind       string `json:"kind"`
		ResourceID string `json:"resource_id"`
		TrackID    int64  `json:"track_id"`
		Ext        string `json:"ext"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	if body.TargetID == "" {
		body.TargetID = "direct"
	}
	if body.Kind == "" {
		body.Kind = stream.KindTrack
	}
	if body.ResourceID == "" {
		if body.TrackID > 0 {
			body.ResourceID = strconv.FormatInt(body.TrackID, 10)
		} else if body.Kind == stream.KindLive {
			body.ResourceID = stream.KindLive
		}
	}
	if body.Ext == "" {
		body.Ext = "mp3"
	}

	minted, err := s.tokens.Mint(body.TargetID, body.Kind, body.ResourceID, body.Ext)
	if err != nil {
		security.WriteJSONError(w, http.StatusBadRequest, security.SanitizeError(err, 180))
		return
	}
	var streamPath string
	if minted.Kind == stream.KindLive {
		streamPath = "/stream/live/" + minted.Token + ".mp3"
	} else {
		streamPath = "/stream/track/" + minted.Token + "/" + minted.ResourceID + "." + minted.Ext
	}
	streamBase := strings.TrimRight(s.cfg.StreamPublicBaseURL, "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"token":       minted.Token,
		"target_id":   minted.TargetID,
		"kind":        minted.Kind,
		"resource_id": minted.ResourceID,
		"ext":         minted.Ext,
		"expires_at":  minted.ExpiresAt,
		"stream_path": streamPath,
		"stream_url":  streamBase + streamPath,
	})
}

func (s *Server) handleGetStreamToken(w http.ResponseWriter, r *http.Request) {
	if s.tokens == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "stream token store unavailable")
		return
	}
	tok := strings.TrimSpace(r.PathValue("token"))
	q := r.URL.Query()
	kind := strings.TrimSpace(q.Get("kind"))
	if kind == "" {
		kind = stream.KindTrack
	}
	resID := strings.TrimSpace(q.Get("resource_id"))
	if resID == "" && kind == stream.KindLive {
		resID = stream.KindLive
	}
	ext := strings.TrimSpace(q.Get("ext"))
	status, err := s.tokens.Validate(tok, kind, resID, ext)
	if err != nil {
		security.WriteJSONError(w, status, security.SanitizeError(err, 120))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"valid":       true,
		"kind":        kind,
		"resource_id": resID,
		"ext":         ext,
	})
}

func (s *Server) handleDeleteStreamToken(w http.ResponseWriter, r *http.Request) {
	if s.tokens == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "stream token store unavailable")
		return
	}
	tok := strings.TrimSpace(r.PathValue("token"))
	revoked := s.tokens.Revoke(tok)
	if !revoked {
		security.WriteJSONError(w, http.StatusNotFound, "token not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": true})
}

func (s *Server) handleRelayStart(w http.ResponseWriter, r *http.Request) {
	if s.relay == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "live relay unavailable")
		return
	}
	var body struct {
		SampleRate int    `json:"sample_rate"`
		Channels   int    `json:"channels"`
		Format     string `json:"format"`
		TargetID   string `json:"target_id"`
	}
	if r.ContentLength != 0 {
		if !readJSONBody(w, r, &body) {
			return
		}
	}
	if body.SampleRate == 0 {
		body.SampleRate = 48000
	}
	if body.Channels == 0 {
		body.Channels = 2
	}
	if body.Format == "" {
		body.Format = "s16le"
	}
	if body.TargetID == "" {
		body.TargetID = "live"
	}

	info, err := s.relay.Start(r.Context(), body.SampleRate, body.Channels, body.Format, body.TargetID)
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, stream.ErrInvalidFormat) {
			status = http.StatusBadRequest
		} else if errors.Is(err, stream.ErrRelayBusy) {
			status = http.StatusConflict
		}
		security.WriteJSONError(w, status, security.SanitizeError(err, 180))
		return
	}
	if s.bus != nil {
		s.bus.Publish("relay", map[string]any{
			"active":          true,
			"session_id":      info.SessionID,
			"stream_url_path": info.StreamURLPath,
			"sample_rate":     info.SampleRate,
			"bitrate_kbps":    info.BitrateKbps,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"session_id":      info.SessionID,
		"token":           info.Token,
		"stream_url_path": info.StreamURLPath,
		"bitrate_kbps":    info.BitrateKbps,
		"sample_rate":     info.SampleRate,
	})
}

func (s *Server) handleRelayChunk(w http.ResponseWriter, r *http.Request) {
	if s.relay == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "live relay unavailable")
		return
	}
	sid := strings.TrimSpace(r.PathValue("sid"))
	if sid == "" || strings.Contains(sid, "/") {
		security.WriteJSONError(w, http.StatusBadRequest, "invalid relay session id")
		return
	}

	var seq int64 = -1
	if seqHdr := strings.TrimSpace(r.Header.Get("X-Relay-Seq")); seqHdr != "" {
		parsedSeq, err := strconv.ParseInt(seqHdr, 10, 64)
		if err != nil || parsedSeq < 0 {
			security.WriteJSONError(w, http.StatusBadRequest, "invalid X-Relay-Seq")
			return
		}
		seq = parsedSeq
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRelayChunkBody+1)
	pcm, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			security.WriteJSONError(w, http.StatusRequestEntityTooLarge, "chunk exceeds 64 KiB limit")
			return
		}
		security.WriteJSONError(w, http.StatusBadRequest, "failed to read chunk body")
		return
	}

	if seq < 0 {
		seq = time.Now().UnixNano()
	}
	if err := s.relay.PushChunk(sid, seq, pcm); err != nil {
		switch {
		case errors.Is(err, stream.ErrUnknownSession):
			security.WriteJSONError(w, http.StatusNotFound, "relay session not found")
		case errors.Is(err, stream.ErrStaleSeq):
			security.WriteJSONError(w, http.StatusConflict, "stale relay sequence")
		case errors.Is(err, stream.ErrChunkTooLarge):
			security.WriteJSONError(w, http.StatusRequestEntityTooLarge, "chunk exceeds max size")
		default:
			security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 180))
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRelayStop(w http.ResponseWriter, r *http.Request) {
	if s.relay == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "live relay unavailable")
		return
	}
	sid := strings.TrimSpace(r.PathValue("sid"))
	if sid == "" || strings.Contains(sid, "/") {
		security.WriteJSONError(w, http.StatusBadRequest, "invalid relay session id")
		return
	}
	err := s.relay.Stop(sid)
	if errors.Is(err, stream.ErrUnknownSession) {
		security.WriteJSONError(w, http.StatusNotFound, "relay session not found")
		return
	}
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 180))
		return
	}
	if s.bus != nil {
		s.bus.Publish("relay", map[string]any{"active": false, "session_id": sid})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "session_id": sid})
}

func parseIDParam(r *http.Request, name string) (int64, bool) {
	raw := strings.TrimSpace(r.PathValue(name))
	if raw == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func parseIntQuery(raw string, def int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return v
}

func parseFloatQuery(raw string, def float64) float64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return def
	}
	return v
}
