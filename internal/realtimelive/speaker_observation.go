package realtimelive

import (
	"encoding/binary"
	"familyrobot/internal/speakerlive"
	"math"
	"time"
)

const minSpeakerRMS = 0.005

// speakerVerdictWait bounds how long a final transcript waits for the label of
// an already-requested observation before falling back to fail-open.
const speakerVerdictWait = 400 * time.Millisecond

type speakerObserver interface {
	Offer(speakerlive.Job) bool
	Close()
}

// hasLowEnergySignal reports whether a 16 kHz PCM16 capture carries non-zero
// audio whose RMS energy falls below minSpeakerRMS (far-field TV or background
// bystander chatter). All-zero synthetic test buffers return false so geometry
// tests that pass make([]byte, N) remain unaffected.
func signalRMS(pcm []byte) (float64, bool) {
	if len(pcm) < 2 {
		return 0, false
	}
	var sum float64
	nonZero := false
	samples := len(pcm) / 2
	for i := 0; i+1 < len(pcm); i += 2 {
		v := int16(binary.LittleEndian.Uint16(pcm[i:]))
		if v != 0 {
			nonZero = true
		}
		f := float64(v) / 32768
		sum += f * f
	}
	return math.Sqrt(sum / float64(samples)), nonZero
}

func hasLowEnergySignal(pcm []byte) bool {
	rms, nonZero := signalRMS(pcm)
	return nonZero && rms < minSpeakerRMS
}

// Session.mu held. Evaluates whether the current input should be rejected as
// far-field low-energy background noise or as a different speaker once the
// session's primary speaker anchor has been established.
func (s *Session) bystanderRejectionLocked(p *pendingInput, pcm []byte, stopRequest bool) string {
	if s.cfg.Speaker == nil || p == nil {
		return ""
	}
	if p.speakerReason == "low_energy" || hasLowEnergySignal(pcm) {
		return "bystander_low_energy"
	}
	// Once an anchor is locked, a different speaker is rejected whenever their
	// capture contests an active reply or playback (overlapped, playbackSeen, or
	// activeOutputAtStart). During actual playback, sub-0.8s non-stop fragments
	// that cannot be verified by the helper are also held back so short video
	// snippets cannot cut an ongoing story; idle turns remain open.
	if !s.speakerFailed && s.speakerAnchor != "" {
		if !p.stopRequested && p.outputOverlap() && p.speakerState == "temporary" && p.speakerLabel != "" && p.speakerLabel != s.speakerAnchor {
			return "bystander_speaker_mismatch"
		}
		if !stopRequest && p.playbackOverlap() && p.speakerState == "uncertain" && p.speakerReason == "too_short" {
			return "bystander_short_overlap"
		}
	}
	return ""
}

// All mutable observation state is serialized with the existing Session mutex.
func (s *Session) beginSpeaker() {
	if s.cfg.Speaker == nil {
		return
	}
	s.mu.Lock()
	if s.lastInput == nil || s.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	s.speakerLatest = s.lastInput.id
	state := "pending"
	if s.speakerFailed {
		state = "unavailable"
	}
	if s.cfg.MemoryOnly {
		event := speakerEvent(speakerlive.Result{ID: s.speakerLatest, State: state})
		_ = s.sendLocked(event)
	}
	s.mu.Unlock()
}

func speakerEvent(r speakerlive.Result) map[string]any {
	if r.State == "unavailable" {
		r.Reason = "observer_unavailable"
	}
	return map[string]any{"type": "speaker_observation", "input_id": r.ID, "state": r.State, "label": r.Label, "start_sample": r.Start, "end_sample": r.End, "elapsed_ms": r.ElapsedMS, "evidence": "turn_taking_test", "reason": r.Reason, "audio_ms": r.AudioMS}
}

func (s *Session) speakerResult(r speakerlive.Result) {
	if s.cfg.Speaker == nil {
		return
	}
	var logReason, anchorLocked string
	var rms float64
	var hasRMS bool
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	if r.State == "unavailable" {
		if !s.speakerFailed && r.Reason != "" {
			logReason = r.Reason
		}
		// The upper layer does not auto-recover a failed observer; a new
		// session naturally recovers by constructing a fresh one. No audio,
		// transcript or path is recorded here.
		s.speakerFailed = true
		if r.ID != s.speakerLatest {
			r = speakerlive.Result{ID: s.speakerLatest, State: "unavailable", Reason: r.Reason}
		}
	} else if r.ID != s.speakerLatest {
		s.mu.Unlock()
		return
	}
	// Permanent helper failure wins even if Offer/validation raced its callback.
	if s.speakerFailed {
		r.State = "unavailable"
		r.Label = ""
		r.Reason = "observer_unavailable"
	} else {
		if s.lastInput != nil && s.lastInput.id == r.ID {
			s.lastInput.speakerState = r.State
			s.lastInput.speakerLabel = r.Label
			s.lastInput.speakerReason = r.Reason
		}
		if s.speakerAnchor == "" && r.State == "temporary" && r.Label != "" {
			for i := len(s.history) - 1; i >= 0; i-- {
				rt := s.history[i]
				if rt.turn.ID == r.ID {
					// The anchor must never come from a capture that could
					// contain the robot's own voice: those turns are filtered
					// as bystanders, so locking them would reject the user for
					// the rest of the session.
					if !rt.overlapped && !rt.playbackSeen && !rt.turn.Cut {
						s.speakerAnchor = r.Label
						anchorLocked = r.Label
					}
					break
				}
			}
		}
	}
	// Release a final transcript that is waiting for this verdict, including
	// the permanent-failure branch above which records no per-input state.
	if s.lastInput != nil && s.lastInput.id == r.ID && s.lastInput.speakerDone != nil {
		close(s.lastInput.speakerDone)
		s.lastInput.speakerDone = nil
	}
	if p := s.inputByIDLocked(r.ID); p != nil && p.speakerRMSValid {
		rms = p.speakerRMS
		hasRMS = true
	}
	// A slow/closed observer cannot cancel the normal speech/model pipeline.
	if s.cfg.MemoryOnly {
		_ = s.sendLocked(speakerEvent(r))
	}
	s.mu.Unlock()
	// Bounded reason only: never audio, transcripts, paths or credentials.
	if logReason != "" {
		_ = s.record("speaker_observer_unavailable", map[string]any{"reason": logReason})
	}
	// Observation outcomes are anonymous labels and bounded reasons, so the
	// production record keeps them too; without them a session whose anchor
	// never locked is invisible after the fact.
	if anchorLocked != "" {
		_ = s.record("speaker_anchor_locked", map[string]any{"id": r.ID, "label": anchorLocked, "audio_ms": r.AudioMS})
	}
	if !s.cfg.MemoryOnly {
		fields := map[string]any{
			"id": r.ID, "state": r.State, "label": r.Label, "reason": r.Reason, "elapsed_ms": r.ElapsedMS, "score": r.Score,
		}
		if hasRMS {
			fields["rms"] = rms
		}
		if r.AnchorScore != nil {
			fields["anchor_score"] = *r.AnchorScore
		}
		if r.FusedScore != nil {
			fields["fused_score"] = *r.FusedScore
		}
		if r.RefScore != nil {
			fields["ref_score"] = *r.RefScore
		}
		_ = s.record("speaker_observation", fields)
	}
}

func (s *Session) inputByIDLocked(id int64) *pendingInput {
	if s.lastInput != nil && s.lastInput.id == id {
		return s.lastInput
	}
	for _, p := range s.items {
		if p != nil && p.id == id {
			return p
		}
	}
	return nil
}

func (s *Session) observeSpeaker(id, start, end int64, pcm []byte, complete bool) {
	s.observeSpeakerFor(id, start, end, pcm, complete, false)
}

// observeSpeakerFor keeps the 0.8 s clip allowance explicit: only a first-turn
// anchor candidate or an anchored capture contesting active output may use the
// shorter gate supported by the realtime helper.
func (s *Session) observeSpeakerFor(id, start, end int64, pcm []byte, complete bool, allowShort bool) {
	if s.cfg.Speaker == nil || s.ctx.Err() != nil {
		return
	}
	rms, _ := signalRMS(pcm)
	roundedRMS := math.Round(rms*10000) / 10000
	s.mu.Lock()
	observer, failed := s.speaker, s.speakerFailed
	// Arm the release signal before offering so a fast callback cannot close
	// nothing, and keep it only for the input this observation belongs to.
	if p := s.lastInput; p != nil && p.id == id && p.speakerState == "" && p.speakerDone == nil {
		p.speakerDone = make(chan struct{})
	}
	if p := s.inputByIDLocked(id); p != nil && len(pcm) >= 2 {
		p.speakerRMS = roundedRMS
		p.speakerRMSValid = true
	}
	s.mu.Unlock()
	if failed {
		s.speakerResult(speakerlive.Result{ID: id, State: "unavailable"})
		return
	}
	ms := min(int64(len(pcm)/32), int64(35000))
	reject := func(state, reason string) {
		s.speakerResult(speakerlive.Result{ID: id, State: state, Reason: reason, AudioMS: ms})
	}
	if !complete || start < 0 || end <= start || int64(len(pcm)) != (end-start)*2 {
		reject("uncertain", "incomplete_span")
		return
	}
	if hasLowEnergySignal(pcm) {
		reject("uncertain", "low_energy")
		return
	}
	minSamples := int64(24000) // 1.5 s: enough audio to call a speaker reliably
	if allowShort {
		minSamples = 12800
	}
	if end-start < minSamples {
		reject("uncertain", "too_short")
		return
	}
	if end-start > 128000 {
		reject("uncertain", "too_long")
		return
	}
	if observer == nil {
		reject("unavailable", "observer_unavailable")
		return
	}
	if !observer.Offer(speakerlive.Job{ID: id, Start: start, End: end, PCM: pcm}) {
		reject("uncertain", "not_queued")
	}
}
