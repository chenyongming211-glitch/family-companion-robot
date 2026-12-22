package realtimelive

import (
	"context"
	"crypto/sha256"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"familyrobot/internal/homework"
)

const inputPCMLimit = 16000 * 2 * 25
const inputItemLimit = 64
const inputTextLimit = 4096

type homeworkCapture struct {
	homeworkLast        string
	previousExplanation int64 // Candidate turn ID at capture, checked against the private task later.
	homeworkPending     bool
}

// Playback belongs to the first retained clause. A check in progress during
// either clause still counts when deciding whether to submit the same work.
func (first homeworkCapture) withTail(tail homeworkCapture) homeworkCapture {
	first.homeworkPending = first.homeworkPending || tail.homeworkPending
	return first
}

// Only the current capture and one confirmed input awaiting classification
// may retain PCM. Retired entries are bounded item-ID
// tombstones so late provider events cannot be reassigned to the next capture.
// Session.mu owns all fields. Observer PCM is a different owned allocation.
type pendingInput struct {
	homeworkCapture
	id                                    int64
	item                                  string
	start                                 int64
	speakerStartValid                     bool
	idleOnReject                          bool
	ended, hadPreview, finalized, retired bool
	stoppedAt                             time.Time
	pcm                                   []byte
	outputAtStart                         *liveTurn
	overlapped                            bool               // Device speech was playing when VAD opened this capture.
	activeOutputAtStart                   bool               // An active reply turn was in flight when VAD opened this capture.
	playbackSeen                          bool               // Device speech was observed playing at some point during this capture.
	overlapSamples                        int64              // First confirmed playhead observed during this capture.
	weakPreview                           string             // At most eight normalized runes until corroborated.
	matchedEchoPreview                    bool               // An earlier preview matched this capture's playing output.
	homeworkEcho                          *[sha256.Size]byte // Matched private preview only, until this input retires.
	homework                              *homeworkTopic     // Snapshot at VAD open, never rebound by a late final.
	reminderReady                         bool
	proposal                              *reminderProposal
	cancelIntent                          context.CancelFunc
	resumeIntent                          chan struct{}
	stopRequested                         bool // An explicit stop_request preview already interrupted playback.
	lastHeldReason                        string
	speakerState                          string
	speakerLabel                          string
	speakerReason                         string
	speakerRMS                            float64
	speakerRMSValid                       bool
	speakerDone                           chan struct{} // Closed with the first verdict for this input.
	carryFrom                             *pendingInput
	carryText                             string
	carryPCM                              []byte
	carryHomework                         homeworkCapture // Follows validated carryText, never an unconfirmed preview.
}

func (p *pendingInput) playbackOverlap() bool {
	return p != nil && (p.overlapped || p.playbackSeen)
}

func (p *pendingInput) outputOverlap() bool {
	return p != nil && (p.overlapped || p.playbackSeen || p.activeOutputAtStart)
}

func carriedCompareRunes(text string) []rune {
	var b strings.Builder
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return []rune(strings.Trim(b.String(), "嗯呃啊哦噢诶欸"))
}

func joinCarriedText(prefix, suffix string) (string, bool) {
	prefix = strings.TrimSpace(prefix)
	suffix = strings.TrimSpace(suffix)
	if prefix == "" {
		return suffix, false
	}
	if suffix == "" {
		return prefix, false
	}
	trimmed := strings.TrimRight(prefix, "。，、！？；：,.!?;: ")
	if trimmed == "" {
		return suffix, false
	}
	// When the user pauses and restarts the sentence from the beginning
	// ("查一下明天呃。" -> "查一下明天杭州的天气。"), keep only the full restarted
	// sentence (and its audio) instead of stuttering the repeated opening prefix.
	prefixRunes := carriedCompareRunes(trimmed)
	suffixRunes := carriedCompareRunes(suffix)
	if len(prefixRunes) >= 3 && len(suffixRunes) >= len(prefixRunes) &&
		string(suffixRunes[:len(prefixRunes)]) == string(prefixRunes) {
		return suffix, true
	}
	return trimmed + "，" + suffix, false
}

func (p *pendingInput) clearCarryLocked() {
	clear(p.carryPCM)
	p.carryPCM = nil
	p.carryText = ""
	p.carryHomework = homeworkCapture{}
}

func retireInputLocked(p *pendingInput) {
	if p == nil {
		return
	}
	if p.carryFrom != nil {
		retireInputLocked(p.carryFrom)
		p.carryFrom = nil
	}
	clear(p.pcm)
	p.pcm = nil
	p.clearCarryLocked()
	p.outputAtStart = nil
	p.weakPreview = ""
	p.homeworkEcho = nil
	p.proposal = nil
	if p.cancelIntent != nil {
		p.cancelIntent()
		p.cancelIntent = nil
	}
	p.retired = true
}

func inputItem(event map[string]any) (string, bool) {
	id, ok := event["item_id"].(string)
	if !ok || id == "" || len(id) > 256 || !utf8.ValidString(id) {
		return "", false
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", false
		}
	}
	return id, true
}

func inputText(value any) (text string, bounded, meaningful bool) {
	text, ok := value.(string)
	if !ok || len(text) > inputTextLimit*utf8.UTFMax || !utf8.ValidString(text) || utf8.RuneCountInString(text) > inputTextLimit {
		return "", false, false
	}
	text = strings.TrimSpace(text)
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return text, true, true
		}
	}
	return text, true, false
}

func (s *Session) discardInputLocked() {
	retireInputLocked(s.lastInput)
	s.lastInput = nil
	s.wakeHomework()
}

// A VAD opening is not a confirmed interruption. Preserve one validated
// utterance until the newer capture passes or fails normal admission.
func (s *Session) releaseHeldHomeworkLocked(restore bool) {
	p := s.heldHomework
	if p == nil {
		return
	}
	s.heldHomework = nil
	if restore && (p.homework == nil || p.homework.ctx.Err() == nil) && !p.retired {
		s.lastInput = p
	} else {
		retireInputLocked(p)
	}
	if p.resumeIntent != nil {
		close(p.resumeIntent)
		p.resumeIntent = nil
	}
}

func (s *Session) rejectInputLocked() {
	s.discardInputLocked()
	s.releaseHeldHomeworkLocked(true)
}

func (s *Session) sendHomeworkIdleLocked() error {
	if s.homeworkIdleLocked() && s.homeworkActive() {
		return s.sendLocked(map[string]any{"type": "status", "code": "homework_idle"})
	}
	return nil
}

// Called with Session.mu held for the current input or its pending prefix.
// Release the lock before recording. A restored request still owns the status.
func (s *Session) rejectFinalLocked(p *pendingInput, fields map[string]any) error {
	var sendErr error
	if s.lastInput == p {
		s.rejectInputLocked()
		if p.homework != nil && p.idleOnReject {
			sendErr = s.sendHomeworkIdleLocked()
		}
	} else {
		if s.lastInput != nil && s.lastInput.carryFrom == p {
			s.lastInput.carryFrom = nil
		}
		retireInputLocked(p)
	}
	s.mu.Unlock()
	if err := s.record("input_rejected", fields); err != nil {
		return err
	}
	return sendErr
}

func (s *Session) closeInputs() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discardInputLocked()
	s.releaseHeldHomeworkLocked(false)
	for _, p := range s.items {
		retireInputLocked(p)
	}
	clear(s.items)
	s.itemOrder = nil
}

func (s *Session) activeOutputLocked() bool {
	rt := s.output
	return rt != nil && !rt.turn.Cut && !rt.turn.PlaybackFinal && !(rt.turn.Sent > 0 && rt.turn.Completed == rt.turn.Sent && closed(rt.done))
}

func (s *Session) startInput(event map[string]any) error {
	item, validItem := inputItem(event)
	if !validItem {
		return nil
	}
	s.mu.Lock()
	if s.ctx.Err() != nil || s.items[item] != nil {
		s.mu.Unlock()
		return nil
	}
	end := s.ring.End
	pos, valid := timestamp(event["audio_start_ms"])
	start := max(int64(0), end-8000)
	if valid && pos >= 0 && pos*16 <= float64(end) {
		start = int64(pos * 16)
	}
	now := time.Now()
	var carryFrom *pendingInput
	topic := s.homeworkTopic.Load()
	if s.heldHomework != nil && s.heldHomework.homework != topic {
		s.releaseHeldHomeworkLocked(false)
	}
	if prev := s.lastInput; prev != nil && prev.cancelIntent != nil && prev.homework == topic {
		s.heldHomework = prev
		s.lastInput = nil
	}
	if prev := s.lastInput; prev != nil && prev.homework == topic && prev.ended && !prev.finalized && !prev.retired &&
		prev.hadPreview && len(prev.pcm) > 0 && start > prev.start && now.Sub(prev.stoppedAt) <= 2*time.Second {
		if prev.carryFrom != nil {
			retireInputLocked(prev.carryFrom)
			prev.carryFrom = nil
		}
		carryFrom = prev
		s.lastInput = nil
	} else {
		s.discardInputLocked()
	}
	s.seq++
	p := &pendingInput{
		id: s.seq, item: item, start: start, homework: topic,
		speakerStartValid: valid && pos >= 0 && pos*16 <= float64(s.providerEnd),
		outputAtStart:     s.output, overlapped: s.speechPlayingLocked(), activeOutputAtStart: s.activeOutputLocked(),
		carryFrom: carryFrom,
	}
	if carryFrom != nil {
		p.carryText, carryFrom.carryText = carryFrom.carryText, ""
		p.carryPCM, carryFrom.carryPCM = carryFrom.carryPCM, nil
		p.carryHomework, carryFrom.carryHomework = carryFrom.carryHomework, homeworkCapture{}
	}
	p.reminderReady = s.reminderReady
	if n := len(s.history); p.reminderReady && s.proposal != nil && n > 0 {
		prev := s.history[n-1]
		if prev.turn.ID == s.proposal.turn && prev.homeworkPlayed && !prev.turn.Cut && now.Before(s.proposal.until) {
			p.proposal = s.proposal
		}
	}
	// A late final or an empty tail may promote the earliest clause.
	// Never grant it confirmation rights acquired by a later capture.
	if carryFrom != nil && carryFrom.proposal != p.proposal {
		p.proposal = nil
	}
	if topic != nil {
		p.homeworkLast = s.lastPlaybackLocked(topic)
		// Capture independently until the final decides whether this clause
		// continues the previous one or replaces it.
		if n := len(s.history); n > 0 {
			prev := s.history[n-1]
			if prev.homeworkFor == topic && prev.homeworkPlayed {
				p.previousExplanation = prev.turn.ID
			}
		}
		active := topic.service.pending.Load()
		p.homeworkPending = active != nil && *active == topic.ref
	}
	p.observePlayback(s.output, now)
	s.lastInput = p
	s.items[item] = p
	s.itemOrder = append(s.itemOrder, item)
	if len(s.itemOrder) > inputItemLimit {
		evicted := s.items[s.itemOrder[0]]
		if evicted != nil && evicted == p.carryFrom {
			p.carryFrom = nil
		}
		if evicted == s.heldHomework {
			s.releaseHeldHomeworkLocked(false)
		}
		retireInputLocked(evicted)
		delete(s.items, s.itemOrder[0])
		s.itemOrder = s.itemOrder[1:]
	}
	var err error
	if !s.activeOutputLocked() && (p.homework == nil || s.homeworkPlayerIdleLocked()) {
		// Preserve thinking while the previous request can still resume.
		// A topic change may retire it before this capture is rejected.
		if p.homework == nil || s.heldHomework == nil {
			err = s.sendLocked(map[string]any{"type": "status", "code": "listening"})
		}
		p.idleOnReject = err == nil
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.beginSpeaker()
	return s.record("speech_started", map[string]any{"id": p.id, "sample": start, "received_end": end, "provider_timestamp": valid, "item_scope": "current"})
}

func (s *Session) stopInput(event map[string]any) error {
	item, validItem := inputItem(event)
	if !validItem {
		return nil
	}
	s.mu.Lock()
	p := s.lastInput
	if s.ctx.Err() != nil || p == nil || p.item != item || p.ended || p.retired {
		s.mu.Unlock()
		return nil
	}
	p.ended = true
	p.stoppedAt = time.Now()
	p.observePlayback(s.output, p.stoppedAt)
	end := s.ring.End
	pos, valid := timestamp(event["audio_end_ms"])
	if valid && pos > 0 {
		end = min(end, int64(pos*16))
	}
	pcm := s.ring.Slice(p.start, end)
	complete := p.speakerStartValid && valid && pos > 0 && pos*16 <= float64(s.providerEnd) && int64(pos*16) == end
	accepted := pcm != nil && len(pcm) <= inputPCMLimit
	if accepted {
		carriedBytes := len(p.carryPCM)
		if p.carryFrom != nil {
			carriedBytes += len(p.carryFrom.pcm)
		}
		if len(pcm)+carriedBytes > inputPCMLimit {
			if p.carryFrom != nil {
				retireInputLocked(p.carryFrom)
				p.carryFrom = nil
			}
			p.clearCarryLocked()
		}
		// The observer can retain its PCM asynchronously; pending-input disposal
		// must never clear or reuse that allocation.
		p.pcm = append([]byte(nil), pcm...)
	} else {
		s.rejectInputLocked()
	}
	idle := !s.activeOutputLocked()
	// Before the session has an anchor, a short non-overlapping turn is still
	// the user introducing themselves. Offer it so the anchor can lock; short
	// clips are never used to reject anyone, so this cannot misfire as a
	// bystander rule.
	anchorCandidate := !p.overlapped && !p.playbackSeen && !s.speakerFailed && s.speakerAnchor == ""
	allowShort := anchorCandidate || (!s.speakerFailed && s.speakerAnchor != "")
	s.mu.Unlock()
	s.observeSpeakerFor(p.id, p.start, end, pcm, complete, allowShort)
	if !accepted {
		if err := s.record("input_rejected", map[string]any{"id": p.id, "reason": "input_too_long_or_incomplete", "had_preview": p.hadPreview, "samples": len(pcm) / 2, "item_scope": "current"}); err != nil {
			return err
		}
		if idle {
			return s.send(map[string]any{"type": "status", "code": "input_too_long"})
		}
		return nil
	}
	return s.record("input_segment", map[string]any{"id": p.id, "samples": len(pcm) / 2, "item_scope": "current", "awaiting_final": true})
}

func (s *Session) previewInput(event map[string]any) error {
	item, validItem := inputItem(event)
	if !validItem {
		return nil
	}
	meaningful, chars := false, 0
	preview := ""
	for _, field := range []string{"text", "stash"} {
		if value, present := event[field]; present {
			text, bounded, hasText := inputText(value)
			if !bounded {
				return nil
			}
			if hasText {
				meaningful = true
				chars = max(chars, utf8.RuneCountInString(text))
			}
			preview += text
		}
	}
	if !meaningful {
		return nil
	}
	s.mu.Lock()
	p := s.lastInput
	if s.ctx.Err() != nil || p == nil || p.item != item || p.retired || p.hadPreview || p.finalized {
		s.mu.Unlock()
		return nil
	}
	// The provider's text and stash can be stable and unstable continuations.
	// Compare their complete content; a matching field cannot hide new words.
	now := time.Now()
	if !p.ended {
		p.observePlayback(s.output, now)
	}
	stable, _ := event["text"].(string)
	decision := s.playbackInputLocked(p, preview, stable, false, now)
	if decision.match {
		p.matchedEchoPreview = true
	}
	if decision.allow && p.outputOverlap() && s.cfg.Speaker != nil {
		captured := p.pcm
		if !p.ended {
			captured = s.ring.Slice(p.start, s.ring.End)
		}
		if reason := s.bystanderRejectionLocked(p, captured, decision.reason == "stop_request"); reason != "" {
			decision = inputDecision{reason: reason}
		}
	}
	// Once VAD has sealed a short capture, a revised preview adds no new
	// audio. Wait for its final before cutting a previously matching output.
	if decision.allow && decision.reason != "stop_request" && p.shortEchoCapture() &&
		s.output == p.outputAtStart && s.speechPlayingLocked() && len(echoOpeningRunes(preview)) <= 8 {
		decision = inputDecision{reason: "awaiting_echo_check"}
	}
	// A locked anchor must not let a bystander cut playback on a streamed
	// preview: the label arrives with the final capture, seconds later. Hold
	// the cut until the verdict lands; explicit stop words keep zero latency.
	if decision.allow && decision.reason != "stop_request" && p.outputOverlap() &&
		s.cfg.Speaker != nil && !s.speakerFailed && s.speakerAnchor != "" && p.speakerState == "" {
		decision = inputDecision{reason: "awaiting_speaker_check"}
	}
	fields := s.inputDecisionFieldsLocked(p, decision, "provider_asr_preview", chars, now)
	if !decision.allow {
		record := p.lastHeldReason != decision.reason
		p.lastHeldReason = decision.reason
		s.mu.Unlock()
		if record {
			return s.record("input_held", fields)
		}
		return nil
	}
	if decision.reason == "stop_request" {
		p.stopRequested = true
	}
	p.hadPreview = true
	s.mu.Unlock()
	if err := s.interruptInput(nil, "provider_asr_preview", p); err != nil {
		return err
	}
	return s.record("input_preview", fields)
}

func (s *Session) finishInput(event map[string]any) error {
	item, validItem := inputItem(event)
	if !validItem {
		return nil
	}
	text, bounded, meaningful := inputText(event["transcript"])
	s.mu.Lock()
	p := s.lastInput
	carrying := false
	if p != nil && p.carryFrom != nil && p.carryFrom.item == item {
		p = p.carryFrom
		carrying = true
	}
	if s.ctx.Err() != nil || p == nil || p.item != item || !p.ended || p.retired || p.finalized {
		s.mu.Unlock()
		return nil
	}
	p.finalized = true
	if !carrying && p.carryFrom != nil {
		retireInputLocked(p.carryFrom)
		p.carryFrom = nil
	}
	if !carrying && bounded && !meaningful && p.carryText != "" {
		// A trailing breath or cough after a validated first clause produces an
		// empty second transcript. Promote the already-validated first clause
		// instead of dropping the user's whole sentence.
		text = p.carryText
		p.homeworkCapture = p.carryHomework
		meaningful = true
		p.hadPreview = true
		if len(p.carryPCM) > 0 {
			clear(p.pcm)
			p.pcm = p.carryPCM
			p.carryPCM = nil
		}
		p.clearCarryLocked()
	}
	if !bounded || !meaningful {
		reason := "empty_transcript"
		if !bounded {
			reason = "invalid_transcript"
		}
		return s.rejectFinalLocked(p, map[string]any{"id": p.id, "reason": reason, "had_preview": p.hadPreview, "item_scope": "current"})
	}
	now := time.Now()
	decision := s.playbackInputLocked(p, text, text, true, now)
	stopRequest := decision.reason == "stop_request" || p.stopRequested
	verdict := ""
	if decision.allow {
		// The preview was held for a verdict that has not landed yet. Wait a
		// bounded time so a bystander is rejected instead of failing open; the
		// observer callback takes s.mu, so the lock is released while waiting.
		// Before the first anchor exists, a non-overlapping turn waits too: its
		// own verdict is what locks the session's speaker, and a lost race here
		// leaves the whole session unfiltered.
		if s.cfg.Speaker != nil && !s.speakerFailed && !p.stopRequested && p.speakerState == "" && p.speakerDone != nil &&
			(p.outputOverlap() || s.speakerAnchor == "") {
			done := p.speakerDone
			s.mu.Unlock()
			select {
			case <-done:
			case <-time.After(speakerVerdictWait):
			case <-s.ctx.Done():
			}
			s.mu.Lock()
			// Fail-open is invisible to the audio path: say so in the record so a
			// slow verdict that let a bystander through can be found later.
			if p.speakerState == "" {
				verdict = "timeout"
			} else {
				verdict = "waited"
			}
			stillValid := s.lastInput == p || (carrying && s.lastInput != nil && s.lastInput.carryFrom == p)
			if s.ctx.Err() != nil || !stillValid || p.retired {
				s.mu.Unlock()
				return nil
			}
			now = time.Now()
		}
		if reason := s.bystanderRejectionLocked(p, p.pcm, stopRequest); reason != "" {
			decision = inputDecision{reason: reason}
		}
	}
	audioCheck := ""
	referenceMS := 0
	if decision.allow && decision.reason != "stop_request" && p.shortEchoCapture() {
		audioCheck = "unavailable"
		if reference := s.capturedEchoReferenceLocked(p); len(reference) != 0 {
			referenceMS = len(reference) / 32 // 16 kHz mono PCM16
			// The output or a new VAD item can retire p and wipe its microphone
			// buffer while the comparison runs. Keep a private bounded copy.
			mic := append([]byte(nil), p.pcm...)
			s.mu.Unlock()
			matched := matchingPlaybackAudio(mic, reference)
			clear(mic)
			clear(reference)
			s.mu.Lock()
			stillValid := s.lastInput == p || (carrying && s.lastInput != nil && s.lastInput.carryFrom == p)
			if s.ctx.Err() != nil || !stillValid || p.retired {
				s.mu.Unlock()
				return nil
			}
			now = time.Now()
			audioCheck = "no_match"
			if matched && s.output == p.outputAtStart {
				audioCheck = "matched"
				decision = inputDecision{reason: "confirmed_playback_echo"}
			}
		}
	}
	fields := s.inputDecisionFieldsLocked(p, decision, "provider_asr_final", utf8.RuneCountInString(text), now)
	if audioCheck != "" {
		fields["playback_audio_check"] = audioCheck
		fields["playback_reference_ms"] = referenceMS
	}
	fields["samples"] = len(p.pcm) / 2
	fields["had_preview"] = p.hadPreview
	if verdict != "" {
		fields["speaker_verdict"] = verdict
	}
	if !decision.allow {
		return s.rejectFinalLocked(p, fields)
	}
	if carrying {
		cur := s.lastInput
		if cur == nil || cur.retired || cur.carryFrom != p {
			retireInputLocked(p)
			s.mu.Unlock()
			return nil
		}
		cur.carryFrom = nil
		name := ""
		if s.product != nil {
			name = s.product.Name()
		}
		if !memoryClearCommand(text, name) {
			joined, restarted := joinCarriedText(cur.carryText, text)
			if restarted {
				cur.clearCarryLocked()
			}
			if cur.carryText == "" {
				cur.carryHomework = p.homeworkCapture
			} else {
				cur.carryHomework = cur.carryHomework.withTail(p.homeworkCapture)
			}
			cur.carryText = joined
			if len(cur.carryPCM)+len(p.pcm)+len(cur.pcm) <= inputPCMLimit {
				cur.carryPCM = append(cur.carryPCM, p.pcm...)
			}
		}
		intoID := cur.id
		retireInputLocked(p)
		s.mu.Unlock()
		if p.reminderReady || p.homework != nil || s.homeworkTopic.Load() != nil {
			return nil // A clause is still private until the joined utterance is classified.
		}
		return s.record("input_carried", map[string]any{"id": p.id, "into_id": intoID, "text": text, "input_decision": fields})
	}
	s.mu.Unlock()
	if err := s.interruptInput(nil, "provider_asr_final", p); err != nil {
		return err
	}
	s.mu.Lock()
	if s.ctx.Err() != nil || s.lastInput != p || p.retired {
		s.mu.Unlock()
		return nil
	}
	if s.output != nil && s.output != p.outputAtStart {
		s.discardInputLocked()
		s.mu.Unlock()
		return nil
	}
	s.releaseHeldHomeworkLocked(false)
	name := ""
	if s.product != nil {
		name = s.product.Name()
	}
	if p.carryText != "" && !memoryClearCommand(p.carryText, name) && !memoryClearCommand(text, name) {
		var restarted bool
		text, restarted = joinCarriedText(p.carryText, text)
		if !restarted {
			p.homeworkCapture = p.carryHomework.withTail(p.homeworkCapture)
			if len(p.carryPCM) > 0 && len(p.carryPCM)+len(p.pcm) <= inputPCMLimit {
				// clearCarryLocked wipes the prefix buffer after the join.
				p.pcm = slices.Concat(p.carryPCM, p.pcm)
			}
		}
	}
	p.clearCarryLocked()
	s.proposal = nil
	if topic := p.homework; topic != nil {
		if s.homeworkPlayerIdleLocked() {
			if err := s.sendLocked(map[string]any{"type": "status", "code": "thinking"}); err != nil {
				s.discardInputLocked()
				s.mu.Unlock()
				return err
			}
		}
		ctx, cancel := context.WithCancel(topic.ctx)
		p.cancelIntent = cancel
		s.mu.Unlock()
		s.spawn(func() { s.routeHomework(ctx, p, text, fields) })
		return nil
	}
	if s.homeworkTopic.Load() != nil {
		// The panel first opened during capture. This utterance has no
		// authenticated panel context and cannot cross into either route.
		s.discardInputLocked()
		err := s.sendHomeworkIdleLocked()
		s.mu.Unlock()
		return err
	}
	if p.reminderReady {
		ctx, cancel := context.WithCancel(s.ctx)
		p.cancelIntent = cancel
		s.mu.Unlock()
		s.spawn(func() { s.routeReminder(ctx, p, text, fields) })
		return nil
	}
	return s.promoteInputLocked(p, text, fields, nil, nil)
}

// Takes ownership of the input and releases Session.mu. Only confirmed
// ordinary turns can enter the public archive and normal reply pipeline.
func (s *Session) promoteInputLocked(p *pendingInput, text string, fields map[string]any, private *homeworkReply, plan *reminderPlan) error {
	if n := len(s.history); n > 0 && private == nil && plan == nil {
		prev := s.history[n-1]
		name := ""
		if s.product != nil {
			name = s.product.Name()
		}
		if prev.homeworkFor == p.homework && prev.turn.ID >= s.memoryFloor && !prev.media && prev.turn.User != "" &&
			!prev.turn.Begun && prev.turn.Sent == 0 && prev.turn.Completed == 0 && prev.turn.Cut &&
			!prev.stoppedAt.IsZero() && p.stoppedAt.Sub(prev.stoppedAt) <= 3*time.Second &&
			!memoryClearCommand(prev.turn.User, name) && !memoryClearCommand(text, name) {
			text, _ = joinCarriedText(prev.turn.User, text)
			s.history = s.history[:n-1]
		}
	}
	pcm := p.pcm
	p.pcm = nil
	overlapped := p.overlapped
	playbackSeen := p.playbackSeen
	speakerState, speakerLabel := p.speakerState, p.speakerLabel
	s.discardInputLocked()
	rt := s.activateTurnLocked(p.id, p.stoppedAt)
	rt.overlapped = overlapped
	rt.playbackSeen = playbackSeen
	rt.homeworkFor = p.homework
	if plan != nil {
		rt.homeworkFor = nil
		rt.homeworkAllowed = s.reminders.allowed
	} else if private == nil {
		rt.turn.User = text
	} else {
		rt.homeworkFor = private.topic
		rt.homeworkReceipt = make(chan struct{})
		rt.homeworkPendingProgress = private.status == homework.Pending && private.intent != "resubmit"
		rt.homeworkAllowed = func() bool { return rt.homeworkFor.ctx.Err() == nil && s.homeworkActive() }
	}
	anchorLocked := ""
	if !overlapped && !playbackSeen && !s.speakerFailed && s.speakerAnchor == "" && speakerState == "temporary" && speakerLabel != "" {
		s.speakerAnchor = speakerLabel
		anchorLocked = speakerLabel
	}
	rt.transcriptOnce.Do(func() { close(rt.transcriptReady) })
	s.mu.Unlock()
	if anchorLocked != "" {
		// The anchor decides who may interrupt for the rest of the session, so
		// record which label claimed it and from which input.
		if err := s.record("speaker_anchor_locked", map[string]any{"id": rt.turn.ID, "label": anchorLocked, "audio_ms": len(pcm) / 32}); err != nil {
			clear(pcm)
			close(rt.done)
			return err
		}
	}
	if plan != nil {
		clear(pcm)
		s.spawn(func() { defer close(rt.done); s.answerReminder(rt, *plan) })
		return nil
	}
	if private != nil {
		clear(pcm)
		s.spawn(func() { defer close(rt.done); s.answerHomework(rt, *private) })
		return nil
	}
	if err := s.record("user_text", map[string]any{"id": rt.turn.ID, "text": text, "input_decision": fields}); err != nil {
		clear(pcm)
		close(rt.done)
		return err
	}
	s.spawn(func() { defer close(rt.done); defer clear(pcm); s.reply(rt, pcm) })
	return nil
}
