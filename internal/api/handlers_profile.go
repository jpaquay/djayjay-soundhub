package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/jpaquay/djayjay-soundhub/internal/auth"
	"github.com/jpaquay/djayjay-soundhub/internal/profile"
	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

func (s *Server) profileBackend() string {
	if s.profiles != nil {
		return s.profiles.Backend()
	}
	return "disabled"
}

func (s *Server) requireProfileTenant(w http.ResponseWriter, r *http.Request) (string, *auth.Principal, bool) {
	if s.profiles == nil {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "profile store unavailable")
		return "", nil, false
	}
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || p == nil {
		security.WriteJSONError(w, http.StatusUnauthorized, "authentication required")
		return "", nil, false
	}
	uid, err := profile.TenantID(p)
	if err != nil {
		security.WriteJSONError(w, http.StatusUnauthorized, "authentication required")
		return "", nil, false
	}
	return uid, p, true
}

func writeProfileErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, profile.ErrUnauthorized):
		security.WriteJSONError(w, http.StatusUnauthorized, "authentication required")
	case errors.Is(err, profile.ErrNotFound):
		security.WriteJSONError(w, http.StatusNotFound, "profile item not found")
	case errors.Is(err, profile.ErrQuotaExceeded):
		security.WriteJSONError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, profile.ErrInvalid):
		security.WriteJSONError(w, http.StatusBadRequest, err.Error())
	default:
		security.WriteJSONError(w, http.StatusInternalServerError, security.SanitizeError(err, 160))
	}
}

func (s *Server) handleGetProfile(w http.ResponseWriter, r *http.Request) {
	uid, p, ok := s.requireProfileTenant(w, r)
	if !ok {
		return
	}
	prof, err := s.profiles.EnsureProfile(r.Context(), uid, p)
	if err != nil {
		writeProfileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"backend": s.profiles.Backend(),
		"profile": prof,
	})
}

func (s *Server) handlePutProfile(w http.ResponseWriter, r *http.Request) {
	uid, p, ok := s.requireProfileTenant(w, r)
	if !ok {
		return
	}
	var body struct {
		DisplayName  *string              `json:"display_name"`
		Preferences  *profile.Preferences `json:"preferences"`
		MIDIMappings map[string]string    `json:"midi_mappings"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	if _, err := s.profiles.EnsureProfile(r.Context(), uid, p); err != nil {
		writeProfileErr(w, err)
		return
	}
	prof, err := s.profiles.UpdateProfile(r.Context(), uid, body.DisplayName, body.Preferences, body.MIDIMappings)
	if err != nil {
		writeProfileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"backend": s.profiles.Backend(),
		"profile": prof,
	})
}

func (s *Server) handleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	uid, _, ok := s.requireProfileTenant(w, r)
	if !ok {
		return
	}
	err := s.profiles.DeleteProfile(r.Context(), uid)
	if err != nil && !errors.Is(err, profile.ErrNotFound) {
		writeProfileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"deleted": true,
	})
}

func (s *Server) handleExportProfile(w http.ResponseWriter, r *http.Request) {
	uid, p, ok := s.requireProfileTenant(w, r)
	if !ok {
		return
	}
	prof, err := s.profiles.EnsureProfile(r.Context(), uid, p)
	if err != nil {
		writeProfileErr(w, err)
		return
	}
	crates, err := s.profiles.ListCrates(r.Context(), uid)
	if err != nil {
		writeProfileErr(w, err)
		return
	}
	cues, err := s.profiles.ListTrackCues(r.Context(), uid)
	if err != nil {
		writeProfileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, profile.ProfileExport{
		Profile:   *prof,
		Crates:    crates,
		TrackCues: cues,
		Backend:   s.profiles.Backend(),
	})
}

func (s *Server) handleListProfileCrates(w http.ResponseWriter, r *http.Request) {
	uid, p, ok := s.requireProfileTenant(w, r)
	if !ok {
		return
	}
	if _, err := s.profiles.EnsureProfile(r.Context(), uid, p); err != nil {
		writeProfileErr(w, err)
		return
	}
	crates, err := s.profiles.ListCrates(r.Context(), uid)
	if err != nil {
		writeProfileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"backend": s.profiles.Backend(),
		"crates":  crates,
	})
}

func (s *Server) handleSaveProfileCrate(w http.ResponseWriter, r *http.Request) {
	uid, p, ok := s.requireProfileTenant(w, r)
	if !ok {
		return
	}
	var body struct {
		ID     string                    `json:"id"`
		Name   string                    `json:"name"`
		Tracks []profile.SavedCrateTrack `json:"tracks"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	if pathID := strings.TrimSpace(r.PathValue("id")); pathID != "" {
		body.ID = pathID
	}
	if _, err := s.profiles.EnsureProfile(r.Context(), uid, p); err != nil {
		writeProfileErr(w, err)
		return
	}
	saved, err := s.profiles.SaveCrate(r.Context(), uid, profile.SavedCrate{
		ID:     body.ID,
		Name:   body.Name,
		Tracks: body.Tracks,
	})
	if err != nil {
		writeProfileErr(w, err)
		return
	}
	status := http.StatusOK
	if strings.TrimSpace(body.ID) == "" {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{
		"ok":      true,
		"backend": s.profiles.Backend(),
		"crate":   saved,
	})
}

func (s *Server) handleDeleteProfileCrate(w http.ResponseWriter, r *http.Request) {
	uid, _, ok := s.requireProfileTenant(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.profiles.DeleteCrate(r.Context(), uid, id); err != nil {
		writeProfileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"deleted_id": id,
	})
}

func (s *Server) handleListTrackCues(w http.ResponseWriter, r *http.Request) {
	uid, p, ok := s.requireProfileTenant(w, r)
	if !ok {
		return
	}
	if _, err := s.profiles.EnsureProfile(r.Context(), uid, p); err != nil {
		writeProfileErr(w, err)
		return
	}
	cues, err := s.profiles.ListTrackCues(r.Context(), uid)
	if err != nil {
		writeProfileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"backend":    s.profiles.Backend(),
		"track_cues": cues,
	})
}

func (s *Server) handleGetTrackCues(w http.ResponseWriter, r *http.Request) {
	uid, p, ok := s.requireProfileTenant(w, r)
	if !ok {
		return
	}
	if _, err := s.profiles.EnsureProfile(r.Context(), uid, p); err != nil {
		writeProfileErr(w, err)
		return
	}
	tc, err := s.profiles.GetTrackCues(r.Context(), uid, strings.TrimSpace(r.PathValue("key")))
	if err != nil {
		writeProfileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"backend":    s.profiles.Backend(),
		"track_cues": tc,
	})
}

func (s *Server) handlePutTrackCues(w http.ResponseWriter, r *http.Request) {
	uid, p, ok := s.requireProfileTenant(w, r)
	if !ok {
		return
	}
	var body struct {
		BPM        float64          `json:"bpm"`
		KeyCamelot string           `json:"key_camelot"`
		MixInMs    int              `json:"mix_in_ms"`
		MixOutMs   int              `json:"mix_out_ms"`
		HotCues    []profile.HotCue `json:"hot_cues"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	if _, err := s.profiles.EnsureProfile(r.Context(), uid, p); err != nil {
		writeProfileErr(w, err)
		return
	}
	saved, err := s.profiles.PutTrackCues(r.Context(), uid, profile.TrackCues{
		TrackKey:   strings.TrimSpace(r.PathValue("key")),
		BPM:        body.BPM,
		KeyCamelot: body.KeyCamelot,
		MixInMs:    body.MixInMs,
		MixOutMs:   body.MixOutMs,
		HotCues:    body.HotCues,
	})
	if err != nil {
		writeProfileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"backend":    s.profiles.Backend(),
		"track_cues": saved,
	})
}

func (s *Server) handleDeleteTrackCues(w http.ResponseWriter, r *http.Request) {
	uid, _, ok := s.requireProfileTenant(w, r)
	if !ok {
		return
	}
	key := strings.TrimSpace(r.PathValue("key"))
	if err := s.profiles.DeleteTrackCues(r.Context(), uid, key); err != nil {
		writeProfileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"deleted_key": key,
	})
}
