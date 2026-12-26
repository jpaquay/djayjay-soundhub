package setplanner

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
)

// Supported energy-arc modes for PlanSet.
const (
	ArcHarmonic = "harmonic"
	ArcWarmUp   = "warm_up"
	ArcPeak     = "peak"
	ArcCooldown = "cooldown"
)

// SetPlanRequest configures harmonic set generation from the catalog.
type SetPlanRequest struct {
	CrateID          int64   `json:"crate_id,omitempty"`
	TrackIDs         []int64 `json:"track_ids,omitempty"`
	Query            string  `json:"query,omitempty"`
	SeedTrackID      int64   `json:"seed_track_id,omitempty"`
	Arc              string  `json:"arc,omitempty"`
	MaxTracks        int     `json:"max_tracks,omitempty"`
	TargetBPM        float64 `json:"target_bpm,omitempty"`
	ExcludeTranscode bool    `json:"exclude_transcode,omitempty"`
}

// PlannedTrack pairs a catalog track with its position, estimated energy, and mix hints.
type PlannedTrack struct {
	Track    catalog.Track `json:"track"`
	Position int           `json:"position"`
	Energy   float64       `json:"energy"`
	MixInMs  int           `json:"mix_in_ms"`
	MixOutMs int           `json:"mix_out_ms"`
}

// PlannedTransition describes the harmonic, BPM, and cue compatibility between adjacent tracks.
type PlannedTransition struct {
	FromTrackID  int64   `json:"from_track_id"`
	ToTrackID    int64   `json:"to_track_id"`
	CamelotScore float64 `json:"camelot_score"`
	Relation     string  `json:"relation"`
	BPMFrom      float64 `json:"bpm_from"`
	BPMTo        float64 `json:"bpm_to"`
	BPMDeltaPct  float64 `json:"bpm_delta_pct"`
	BridgeMode   string  `json:"bridge_mode"`
	Score        float64 `json:"score"`
	MixInMs      int     `json:"mix_in_ms"`
	MixOutMs     int     `json:"mix_out_ms"`
}

// SkippedTrack documents why an ineligible track (e.g., drm_m4p or unsupported) was excluded.
type SkippedTrack struct {
	TrackID int64  `json:"track_id"`
	Title   string `json:"title"`
	Artist  string `json:"artist"`
	Reason  string `json:"reason"`
}

// SetPlanResponse is returned by PlanSet with ordered tracks, transitions, and skipped items.
type SetPlanResponse struct {
	Arc         string              `json:"arc"`
	Tracks      []PlannedTrack      `json:"tracks"`
	Transitions []PlannedTransition `json:"transitions"`
	Skipped     []SkippedTrack      `json:"skipped"`
	AvgScore    float64             `json:"avg_score"`
}

type candidate struct {
	track  catalog.Track
	energy float64
}

type beamState struct {
	order       []int
	used        []bool
	transitions []PlannedTransition
	totalCost   float64
}

// PlanSet generates a harmonically ordered, BPM-bridged, energy-arced DJ set
// using beam search while excluding drm_m4p and unsupported tracks.
func PlanSet(ctx context.Context, store *catalog.Store, req SetPlanRequest) (*SetPlanResponse, error) {
	if store == nil {
		return nil, errors.New("setplanner: store must not be nil")
	}
	arc, err := normalizeArc(req.Arc)
	if err != nil {
		return nil, err
	}

	rawTracks, err := loadCandidateTracks(ctx, store, req)
	if err != nil {
		return nil, err
	}

	eligible := make([]candidate, 0, len(rawTracks))
	skipped := make([]SkippedTrack, 0)

	for _, t := range rawTracks {
		reason := effectivePlayableReason(t)
		if reason == catalog.PlayableDRMM4P || reason == catalog.PlayableUnsupported {
			skipped = append(skipped, SkippedTrack{
				TrackID: t.ID,
				Title:   t.Title,
				Artist:  t.Artist,
				Reason:  reason,
			})
			continue
		}
		if req.ExcludeTranscode && reason == catalog.PlayableTranscode {
			skipped = append(skipped, SkippedTrack{
				TrackID: t.ID,
				Title:   t.Title,
				Artist:  t.Artist,
				Reason:  reason,
			})
			continue
		}
		eligible = append(eligible, candidate{
			track:  t,
			energy: estimateEnergy(t),
		})
	}

	resp := &SetPlanResponse{
		Arc:         arc,
		Tracks:      []PlannedTrack{},
		Transitions: []PlannedTransition{},
		Skipped:     skipped,
	}
	if len(eligible) == 0 {
		return resp, nil
	}

	maxTracks := req.MaxTracks
	if maxTracks <= 0 || maxTracks > len(eligible) {
		maxTracks = len(eligible)
	}

	best := runBeamSearch(eligible, arc, maxTracks, req.SeedTrackID, req.TargetBPM)

	resp.Tracks = make([]PlannedTrack, len(best.order))
	for pos, idx := range best.order {
		c := eligible[idx]
		mixIn, mixOut := computeMixHints(c.track)
		resp.Tracks[pos] = PlannedTrack{
			Track:    c.track,
			Position: pos,
			Energy:   math.Round(c.energy*1000) / 1000,
			MixInMs:  mixIn,
			MixOutMs: mixOut,
		}
	}
	resp.Transitions = best.transitions
	if len(best.transitions) > 0 {
		var sum float64
		for _, tr := range best.transitions {
			sum += tr.Score
		}
		resp.AvgScore = math.Round((sum/float64(len(best.transitions)))*100) / 100
	}
	return resp, nil
}

func normalizeArc(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto", "harmonic":
		return ArcHarmonic, nil
	case "warm_up", "warmup":
		return ArcWarmUp, nil
	case "peak":
		return ArcPeak, nil
	case "cooldown", "winddown", "wind_down":
		return ArcCooldown, nil
	default:
		return "", fmt.Errorf("setplanner: unsupported arc %q", raw)
	}
}

func loadCandidateTracks(ctx context.Context, store *catalog.Store, req SetPlanRequest) ([]catalog.Track, error) {
	if len(req.TrackIDs) > 0 {
		tracks := make([]catalog.Track, 0, len(req.TrackIDs))
		seen := make(map[int64]struct{}, len(req.TrackIDs))
		for _, id := range req.TrackIDs {
			if id <= 0 {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			t, err := store.GetTrack(ctx, id)
			if errors.Is(err, catalog.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			tracks = append(tracks, *t)
		}
		return tracks, nil
	}

	res, err := store.Search(ctx, catalog.SearchOpts{
		Query:   req.Query,
		CrateID: req.CrateID,
		Limit:   500,
	})
	if err != nil {
		return nil, err
	}
	tracks := res.Tracks

	if req.SeedTrackID > 0 {
		found := false
		for _, t := range tracks {
			if t.ID == req.SeedTrackID {
				found = true
				break
			}
		}
		if !found {
			seed, err := store.GetTrack(ctx, req.SeedTrackID)
			if err != nil && !errors.Is(err, catalog.ErrNotFound) {
				return nil, err
			}
			if seed != nil {
				tracks = append([]catalog.Track{*seed}, tracks...)
			}
		}
	}
	return tracks, nil
}

func effectivePlayableReason(t catalog.Track) string {
	switch strings.ToLower(strings.TrimSpace(t.PlayableReason)) {
	case catalog.PlayableNative, catalog.PlayableTranscode, catalog.PlayableDRMM4P, catalog.PlayableUnsupported:
		return strings.ToLower(strings.TrimSpace(t.PlayableReason))
	}
	_, reason := catalog.ClassifyFormat(t.Path, nil)
	return reason
}

func estimateEnergy(t catalog.Track) float64 {
	energy := 0.52
	if t.BPM >= 20 && t.BPM <= 300 {
		bpmNorm := (t.BPM - 85.0) / 65.0
		if bpmNorm < 0 {
			bpmNorm = 0
		} else if bpmNorm > 1 {
			bpmNorm = 1
		}
		energy = 0.25 + 0.60*bpmNorm
	}
	if t.LUFS < 0 && t.LUFS >= -40 {
		// Map -20..-5 LUFS into [-0.12, +0.15] adjustment.
		lufsNorm := (t.LUFS + 14.0) / 10.0
		energy += math.Max(-0.15, math.Min(0.15, lufsNorm*0.12))
	}
	g := strings.ToLower(t.Genre)
	switch {
	case strings.Contains(g, "ambient"), strings.Contains(g, "chill"), strings.Contains(g, "downtempo"), strings.Contains(g, "acoustic"):
		energy -= 0.18
	case strings.Contains(g, "techno"), strings.Contains(g, "hard"), strings.Contains(g, "drum & bass"), strings.Contains(g, "dnb"), strings.Contains(g, "trance"):
		energy += 0.12
	case strings.Contains(g, "house"), strings.Contains(g, "electro"), strings.Contains(g, "disco"):
		energy += 0.04
	}
	if energy < 0.05 {
		return 0.05
	}
	if energy > 0.98 {
		return 0.98
	}
	return energy
}

func targetEnergy(arc string, progress float64) float64 {
	p := math.Max(0.0, math.Min(1.0, progress))
	switch arc {
	case ArcWarmUp:
		return 0.28 + 0.40*p
	case ArcPeak:
		return 0.78 + 0.16*(1.0-math.Abs(2.0*p-1.0))
	case ArcCooldown:
		return 0.76 - 0.44*p
	default: // ArcHarmonic
		if p < 0.65 {
			return 0.45 + 0.32*(p/0.65)
		}
		return 0.77 - 0.20*((p-0.65)/0.35)
	}
}

func runBeamSearch(eligible []candidate, arc string, maxTracks int, seedTrackID int64, targetBPM float64) beamState {
	n := len(eligible)
	beamWidth := 4
	if n > 60 {
		beamWidth = 1
	}

	e0 := targetEnergy(arc, 0)
	startCandidates := make([]int, 0, n)
	seedIdx := -1
	for i, c := range eligible {
		if seedTrackID > 0 && c.track.ID == seedTrackID {
			seedIdx = i
			break
		}
		startCandidates = append(startCandidates, i)
	}

	var beams []beamState
	if seedIdx >= 0 {
		used := make([]bool, n)
		used[seedIdx] = true
		beams = []beamState{{
			order: []int{seedIdx},
			used:  used,
		}}
	} else {
		sort.Slice(startCandidates, func(a, b int) bool {
			ca := startScore(eligible[startCandidates[a]], e0, targetBPM, arc)
			cb := startScore(eligible[startCandidates[b]], e0, targetBPM, arc)
			if ca != cb {
				return ca < cb
			}
			return eligible[startCandidates[a]].track.ID < eligible[startCandidates[b]].track.ID
		})
		if len(startCandidates) > beamWidth {
			startCandidates = startCandidates[:beamWidth]
		}
		if arc != ArcHarmonic && len(startCandidates) > 1 {
			// In explicit energy-arc modes (warm_up, peak, cooldown), anchor the opening track
			// strictly to the curve's starting energy rather than letting low-energy harmonic chains win.
			startCandidates = startCandidates[:1]
		}
		for _, idx := range startCandidates {
			used := make([]bool, n)
			used[idx] = true
			beams = append(beams, beamState{
				order:     []int{idx},
				used:      used,
				totalCost: startScore(eligible[idx], e0, targetBPM, arc),
			})
		}
	}

	energyWeight := 1.2
	if arc != ArcHarmonic {
		energyWeight = 8.0
	}

	for step := 1; step < maxTracks; step++ {
		progress := float64(step) / float64(max(1, maxTracks-1))
		eTarget := targetEnergy(arc, progress)

		nextBeams := make([]beamState, 0, len(beams)*min(8, n))
		for _, b := range beams {
			prevIdx := b.order[len(b.order)-1]
			prev := eligible[prevIdx]

			for candIdx := 0; candIdx < n; candIdx++ {
				if b.used[candIdx] {
					continue
				}
				cand := eligible[candIdx]
				tr, stepCost := scoreTransition(prev, cand, eTarget, energyWeight, arc)

				usedCopy := make([]bool, n)
				copy(usedCopy, b.used)
				usedCopy[candIdx] = true

				orderCopy := make([]int, len(b.order)+1)
				copy(orderCopy, b.order)
				orderCopy[len(b.order)] = candIdx

				trCopy := make([]PlannedTransition, len(b.transitions)+1)
				copy(trCopy, b.transitions)
				trCopy[len(b.transitions)] = tr

				nextBeams = append(nextBeams, beamState{
					order:       orderCopy,
					used:        usedCopy,
					transitions: trCopy,
					totalCost:   b.totalCost + stepCost,
				})
			}
		}
		if len(nextBeams) == 0 {
			break
		}
		sort.Slice(nextBeams, func(i, j int) bool {
			if nextBeams[i].totalCost != nextBeams[j].totalCost {
				return nextBeams[i].totalCost < nextBeams[j].totalCost
			}
			li := nextBeams[i].order[len(nextBeams[i].order)-1]
			lj := nextBeams[j].order[len(nextBeams[j].order)-1]
			return eligible[li].track.ID < eligible[lj].track.ID
		})
		if len(nextBeams) > beamWidth {
			nextBeams = nextBeams[:beamWidth]
		}
		beams = nextBeams
	}

	return beams[0]
}

func startScore(c candidate, e0, targetBPM float64, arc string) float64 {
	weight := 2.5
	if arc != ArcHarmonic {
		weight = 4.5
	}
	cost := math.Abs(c.energy-e0) * weight
	if targetBPM > 0 && c.track.BPM > 0 {
		bpmCost, _, _ := bpmCompatibility(targetBPM, c.track.BPM)
		cost += bpmCost * 0.5
	}
	if _, _, ok := catalog.ParseCamelot(c.track.KeyCamelot); ok {
		cost -= 0.25
	}
	return cost
}

func scoreTransition(prev, cand candidate, eTarget, energyWeight float64, arc string) (PlannedTransition, float64) {
	rel, camScore, camCost := camelotCost(prev.track.KeyCamelot, cand.track.KeyCamelot)
	bpmCost, deltaPct, bridgeMode := bpmCompatibility(prev.track.BPM, cand.track.BPM)
	energyCost := math.Abs(cand.energy-eTarget) * energyWeight
	switch arc {
	case ArcWarmUp:
		if cand.energy < prev.energy {
			energyCost += (prev.energy - cand.energy) * 6.0
		}
	case ArcCooldown:
		if cand.energy > prev.energy {
			energyCost += (cand.energy - prev.energy) * 6.0
		}
	}

	totalCost := camCost + bpmCost + energyCost
	score := math.Max(0.0, math.Min(10.0, 10.0-totalCost))
	score = math.Round(score*100) / 100

	prevIn, prevOut := computeMixHints(prev.track)
	candIn, _ := computeMixHints(cand.track)
	_ = prevIn

	return PlannedTransition{
		FromTrackID:  prev.track.ID,
		ToTrackID:    cand.track.ID,
		CamelotScore: camScore,
		Relation:     rel,
		BPMFrom:      prev.track.BPM,
		BPMTo:        cand.track.BPM,
		BPMDeltaPct:  deltaPct,
		BridgeMode:   bridgeMode,
		Score:        score,
		MixInMs:      candIn,
		MixOutMs:     prevOut,
	}, totalCost
}

func camelotCost(keyA, keyB string) (relation string, score float64, cost float64) {
	n1, m1, ok1 := catalog.ParseCamelot(keyA)
	n2, m2, ok2 := catalog.ParseCamelot(keyB)
	if !ok1 || !ok2 {
		return "UNKNOWN", 0.0, 2.5
	}
	score = catalog.CamelotCompatibility(keyA, keyB)
	if n1 == n2 && m1 == m2 {
		return "=", score, 0.0
	}
	if n1 == n2 && m1 != m2 {
		return "REL", score, 0.8
	}
	if m1 == m2 {
		fwd := (n2 - n1 + 12) % 12
		bwd := (n1 - n2 + 12) % 12
		if fwd == 1 {
			return "+1", score, 0.7
		}
		if bwd == 1 {
			return "-1", score, 0.8
		}
		if fwd == 2 {
			return "+2", score, 1.8
		}
	}
	return "CLASH", 0.0, 6.0
}

func bpmCompatibility(bpmA, bpmB float64) (cost float64, deltaPct float64, bridgeMode string) {
	if bpmA <= 0 || bpmB <= 0 {
		return 1.2, 0, "direct"
	}
	type candidateScale struct {
		bpm  float64
		mode string
	}
	options := []candidateScale{
		{bpmB, "direct"},
		{bpmB * 2.0, "double_time"},
		{bpmB * 0.5, "half_time"},
	}
	bestPct := math.Inf(1)
	bestMode := "direct"
	for _, opt := range options {
		pct := math.Abs(opt.bpm-bpmA) / bpmA
		if pct < bestPct {
			bestPct = pct
			bestMode = opt.mode
		}
	}
	deltaPct = math.Round(bestPct*10000) / 100
	switch {
	case bestPct <= 0.03:
		cost = bestPct * 10.0
	case bestPct <= 0.06:
		cost = 0.5 + (bestPct-0.03)*30.0
	case bestPct <= 0.12:
		cost = 1.4 + (bestPct-0.06)*45.0
		if bestMode == "direct" {
			bestMode = "pitch_bend"
		}
	default:
		cost = 4.1 + math.Min(6.0, (bestPct-0.12)*30.0)
		if bestMode == "direct" {
			bestMode = "pitch_bend"
		}
	}
	if bestMode != "direct" {
		// Slight preference for direct BPM match over half/double-time at equal delta.
		cost += 0.15
	}
	return cost, deltaPct, bestMode
}

func computeMixHints(t catalog.Track) (mixInMs, mixOutMs int) {
	mixInMs = t.MixInMs
	mixOutMs = t.MixOutMs
	if t.DurationMs <= 0 {
		return mixInMs, mixOutMs
	}

	phraseMs := 16000
	if t.BPM >= 40 && t.BPM <= 240 {
		// 16 beats (4 bars) in milliseconds.
		phraseMs = int(math.Round((16.0 * 60000.0) / t.BPM))
	}
	maxPhrase := t.DurationMs / 4
	if phraseMs > maxPhrase {
		phraseMs = maxPhrase
	}

	if mixInMs <= 0 && t.DurationMs >= 20000 {
		mixInMs = phraseMs
	}
	if mixOutMs <= 0 && t.DurationMs >= 20000 {
		mixOutMs = t.DurationMs - phraseMs
		if mixOutMs < mixInMs {
			mixOutMs = t.DurationMs
		}
	}
	if mixInMs > t.DurationMs {
		mixInMs = t.DurationMs
	}
	if mixOutMs > t.DurationMs {
		mixOutMs = t.DurationMs
	}
	return mixInMs, mixOutMs
}
