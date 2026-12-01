package realtimelive

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"familyrobot/internal/realtimeaudio"
	"familyrobot/internal/realtimestate"
	"familyrobot/internal/speakerlive"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

type speakerCaptureWire struct{ events []map[string]any }

func (w *speakerCaptureWire) decodeAudio([]byte, *realtimeaudio.Codec) ([]byte, error) {
	return nil, nil
}
func (w *speakerCaptureWire) control([]byte) (map[string]any, error) { return nil, nil }
func (w *speakerCaptureWire) sendEvent(e map[string]any) error {
	w.events = append(w.events, e)
	return nil
}
func (w *speakerCaptureWire) sendAudio(int64, []byte) error { return nil }
func (w *speakerCaptureWire) normalizeReceipt(*realtimestate.Turn, map[string]any) (map[string]any, error) {
	return nil, nil
}

type speakerCaptureObserver struct {
	jobs   []speakerlive.Job
	accept bool
}

func (o *speakerCaptureObserver) Offer(j speakerlive.Job) bool {
	o.jobs = append(o.jobs, j)
	return o.accept
}
func (*speakerCaptureObserver) Close() {}
func observationSession(t *testing.T) (*Session, *speakerCaptureWire, *speakerCaptureObserver) {
	t.Helper()
	server, _ := testSocket(t)
	s := NewSession(server, Config{MemoryOnly: true, Speaker: &speakerlive.Config{}}, t.TempDir(), nil)
	w := &speakerCaptureWire{}
	o := &speakerCaptureObserver{accept: true}
	s.wire = w
	s.speaker = o
	t.Cleanup(s.cancel)
	return s, w, o
}
func TestSpeakerRequiresCompleteSourceSpan(t *testing.T) {
	for _, tc := range []struct {
		name       string
		start, end int64
		size       int
		valid      bool
	}{
		{"missing_timestamp", 0, 32000, 64000, false},
		{"short", 0, 16000, 32000, true},
		{"partial", 0, 32000, 48000, true},
		{"too_long", 0, 128001, 256002, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, w, o := observationSession(t)
			s.speakerLatest = 1
			s.observeSpeaker(1, tc.start, tc.end, make([]byte, tc.size), tc.valid)
			if len(o.jobs) != 0 || len(w.events) != 1 || w.events[0]["state"] != "uncertain" {
				t.Fatalf("unsafe span accepted: %+v %+v", o.jobs, w.events)
			}
		})
	}
}
func TestSpeakerUsesExactSpanAndRejectsLateIdentity(t *testing.T) {
	s, w, o := observationSession(t)
	s.speakerLatest = 2
	s.observeSpeaker(2, 16000, 48000, make([]byte, 64000), true)
	if len(o.jobs) != 1 || o.jobs[0].Start != 16000 || o.jobs[0].End != 48000 || o.jobs[0].ID != 2 {
		t.Fatal(o.jobs)
	}
	s.speakerResult(speakerlive.Result{ID: 1, Start: 0, End: 32000, State: "temporary", Label: "guest_1"})
	if len(w.events) != 0 {
		t.Fatal("late identity replaced current input")
	}
	s.speakerResult(speakerlive.Result{ID: 2, Start: 16000, End: 48000, State: "temporary", Label: "guest_2"})
	if len(w.events) != 1 || w.events[0]["label"] != "guest_2" {
		t.Fatal(w.events)
	}
	s.cancel()
	s.speakerResult(speakerlive.Result{ID: 2, State: "unavailable"})
	if len(w.events) != 1 {
		t.Fatal("post-close identity emitted")
	}
}
func TestSpeakerDisabledNeverOffers(t *testing.T) {
	s, w, o := observationSession(t)
	s.cfg.Speaker = nil
	s.speakerLatest = 1
	s.observeSpeaker(1, 0, 32000, make([]byte, 64000), true)
	if len(o.jobs) != 0 || len(w.events) != 0 {
		t.Fatal("disabled speaker performed analysis")
	}
}
func TestSpeakerFailureDoesNotCancelConversation(t *testing.T) {
	s, w, _ := observationSession(t)
	s.speakerLatest = 3
	s.speakerResult(speakerlive.Result{State: "unavailable"})
	if s.ctx.Err() != nil || len(w.events) != 1 || w.events[0]["input_id"] != int64(3) {
		t.Fatal("speaker failure interrupted conversation")
	}
	// Session teardown remains independent from turn cancellation.
	ctx, cancel := context.WithCancel(s.ctx)
	cancel()
	if ctx.Err() == nil || s.ctx.Err() != nil {
		t.Fatal("bad cancellation isolation")
	}
}

func TestSpeakerLateFailureMarksObserverUnavailable(t *testing.T) {
	s, w, _ := observationSession(t)
	s.speakerLatest = 2
	s.speakerResult(speakerlive.Result{ID: 1, Start: 0, End: 32000, State: "unavailable"})
	if !s.speakerFailed || len(w.events) != 1 || w.events[0]["input_id"] != int64(2) || w.events[0]["state"] != "unavailable" {
		t.Fatal("helper death was mistaken for a discardable old identity", w.events)
	}
}

type channelSpeakerObserver struct{ jobs chan speakerlive.Job }

func (o *channelSpeakerObserver) Offer(job speakerlive.Job) bool { o.jobs <- job; return true }
func (*channelSpeakerObserver) Close()                           {}

func TestSpeakerListenerGeneratesWithoutAwaitingIdentity(t *testing.T) {
	s, _, _ := observationSession(t)
	product, err := realtimestate.LoadProduct("../../config/product-identity.json")
	if err != nil {
		t.Fatal(err)
	}
	s.product = product
	provider, source := testSocket(t)
	s.listener.conn = provider
	observer := &channelSpeakerObserver{jobs: make(chan speakerlive.Job, 1)}
	s.speaker = observer
	if err := s.ring.Append(make([]byte, 64000)); err != nil {
		t.Fatal(err)
	}
	s.providerEnd = 32000
	generated := make(chan struct{}, 1)
	s.generate = func(ctx context.Context, id int64, prompt string, pcm []byte, emit func(string, []byte) error) error {
		generated <- struct{}{}
		return errors.New("synthetic_stop")
	}
	done := make(chan error, 1)
	go func() { done <- s.listen() }()
	defer func() { s.cancel(); s.listener.Close(); <-done; s.wg.Wait() }()
	if err := source.WriteJSON(map[string]any{"type": "input_audio_buffer.speech_started", "item_id": "speaker-input", "audio_start_ms": 0}); err != nil {
		t.Fatal(err)
	}
	if err := source.WriteJSON(map[string]any{"type": "input_audio_buffer.speech_stopped", "item_id": "speaker-input", "audio_end_ms": 2000}); err != nil {
		t.Fatal(err)
	}
	select {
	case job := <-observer.jobs:
		if job.ID != 1 || job.Start != 0 || job.End != 32000 || len(job.PCM) != 64000 {
			t.Fatal(job)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("VAD span did not reach observer")
	}
	// Final ASR is required for voice admission; the fake speaker observer
	// intentionally never emits an identity result.
	if err := source.WriteJSON(map[string]any{"type": "input_audio_buffer.committed", "item_id": "speaker-input"}); err != nil {
		t.Fatal(err)
	}
	if err := source.WriteJSON(map[string]any{"type": "conversation.item.input_audio_transcription.completed", "item_id": "speaker-input", "transcript": "讲个故事"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-generated:
	case <-time.After(2 * time.Second):
		t.Fatal("normal reply waited for identification")
	}
	if entries, err := os.ReadDir(s.directory); err != nil || len(entries) != 0 {
		t.Fatal("listener wrote private body", entries, err)
	}
}

func TestSpeakerTerminalFailureSurvivesShortInput(t *testing.T) {
	s, w, _ := observationSession(t)
	s.speakerLatest = 1
	s.speakerFailed = true
	s.observeSpeaker(1, 0, 16000, make([]byte, 32000), false)
	if len(w.events) != 1 || w.events[0]["state"] != "unavailable" {
		t.Fatal("terminal failure overwritten by uncertain", w.events)
	}
}

func TestSpeakerLongRejectedInputClearsPending(t *testing.T) {
	s, w, o := observationSession(t)
	provider, source := testSocket(t)
	s.listener.conn = provider
	if err := s.ring.Append(make([]byte, 416000*2)); err != nil {
		t.Fatal(err)
	}
	s.providerEnd = 416000
	done := make(chan error, 1)
	go func() { done <- s.listen() }()
	_ = source.WriteJSON(map[string]any{"type": "input_audio_buffer.speech_started", "item_id": "speaker-input", "audio_start_ms": 0})
	_ = source.WriteJSON(map[string]any{"type": "input_audio_buffer.speech_stopped", "item_id": "speaker-input", "audio_end_ms": 26000})
	_ = source.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		s.listener.Close()
		t.Fatal("listener did not finish")
	}
	states := []string{}
	for _, event := range w.events {
		if event["type"] == "speaker_observation" {
			states = append(states, event["state"].(string))
		}
	}
	if len(states) != 2 || states[0] != "pending" || states[1] != "uncertain" || len(o.jobs) != 0 {
		t.Fatal("rejected long input left a pending observation", states)
	}
	for _, event := range w.events {
		if event["type"] == "speaker_observation" && event["state"] == "uncertain" && (event["reason"] != "too_long" || event["audio_ms"] != int64(26000)) {
			t.Fatal("complete long input lost known duration", event)
		}
	}
}

type failingOfferObserver struct{ session *Session }

func (o *failingOfferObserver) Offer(job speakerlive.Job) bool {
	o.session.speakerResult(speakerlive.Result{ID: job.ID, State: "unavailable"})
	return false
}
func (*failingOfferObserver) Close() {}
func TestSpeakerFailureDuringOfferCannotBeOverwritten(t *testing.T) {
	s, w, _ := observationSession(t)
	s.speakerLatest = 1
	s.speaker = &failingOfferObserver{session: s}
	s.observeSpeaker(1, 0, 32000, make([]byte, 64000), true)
	for _, event := range w.events {
		if event["state"] != "unavailable" {
			t.Fatal("terminal state overwritten during Offer", w.events)
		}
	}
}

func TestSpeakerRejectionReasonAndAudioLength(t *testing.T) {
	for _, tc := range []struct {
		name       string
		start, end int64
		bytes      int
		complete   bool
		reason     string
		ms         int64
	}{
		{"source", 0, 32000, 64000, false, "incomplete_span", 2000},
		{"short", 0, 16000, 32000, true, "too_short", 1000},
		{"long", 0, 128001, 256002, true, "too_long", 8000},
		{"missing", 0, 32000, 48000, true, "incomplete_span", 1500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, w, _ := observationSession(t)
			s.speakerLatest = 1
			s.observeSpeaker(1, tc.start, tc.end, make([]byte, tc.bytes), tc.complete)
			if len(w.events) != 1 || w.events[0]["reason"] != tc.reason || w.events[0]["audio_ms"] != tc.ms {
				t.Fatal("rejection reason missing or incorrect", w.events)
			}
		})
	}
	s, w, o := observationSession(t)
	s.speakerLatest = 1
	o.accept = false
	s.observeSpeaker(1, 0, 32000, make([]byte, 64000), true)
	if len(w.events) != 1 || w.events[0]["reason"] != "not_queued" {
		t.Fatal(w.events)
	}
}
func TestSpeakerUnavailableHasUnambiguousReason(t *testing.T) {
	s, w, _ := observationSession(t)
	s.speakerLatest = 1
	s.speakerFailed = true
	s.observeSpeaker(1, 0, 16000, make([]byte, 32000), false)
	if len(w.events) != 1 || w.events[0]["reason"] != "observer_unavailable" {
		t.Fatal(w.events)
	}
}

func TestSpeakerReasonReachesCurrentWindow(t *testing.T) {
	s, w, _ := observationSession(t)
	s.speakerLatest = 1
	s.speakerResult(speakerlive.Result{ID: 1, Start: 16000, End: 48000, State: "uncertain", Reason: "match_uncertain", AudioMS: 2000})
	if len(w.events) != 1 || w.events[0]["reason"] != "match_uncertain" || w.events[0]["audio_ms"] != int64(2000) {
		t.Fatal(w.events)
	}
	s.speakerResult(speakerlive.Result{State: "unavailable"})
	s.speakerResult(speakerlive.Result{ID: 1, State: "uncertain", Reason: "low_energy", AudioMS: 2000})
	if last := w.events[len(w.events)-1]; last["state"] != "unavailable" || last["reason"] != "observer_unavailable" {
		t.Fatal(last)
	}
}

func makeAmplitudePCM(samples int, amp int16) []byte {
	buf := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		binary.LittleEndian.PutUint16(buf[i*2:], uint16(amp))
	}
	return buf
}

func TestSpeakerPhase1BystanderFilteringAndSessionAnchor(t *testing.T) {
	t.Run("low_energy_bystander_rejected_even_under_1500ms", func(t *testing.T) {
		r := newAdmissionRig(t, func(s *Session) {
			s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
			s.cfg.Speaker = &speakerlive.Config{}
			s.speaker = &speakerCaptureObserver{accept: true}
			s.ring = realtimestate.NewAudioRing(16000 * 10)
			// Amplitude 20 -> 20/32768 = 0.00061 < minSpeakerRMS (0.005).
			_ = s.ring.Append(makeAmplitudePCM(16000*2, 20))
			s.providerEnd = 16000 * 2
		})
		old := echoOutput(t, r, "我正在给你讲一个故事，内容很长。", 15)
		if err := r.s.receiveReceipt(echoReceipt(old, 12960)); err != nil {
			t.Fatal(err)
		}
		r.event(t, "input_audio_buffer.speech_started", "low-tv", map[string]any{"audio_start_ms": 0})
		r.preview(t, "low-tv", "text", "旁边电视里说的台词")
		r.event(t, "input_audio_buffer.speech_stopped", "low-tv", map[string]any{"audio_end_ms": 800})
		r.final(t, "low-tv", "旁边电视里说的台词")
		r.sync(t)
		r.s.mu.Lock()
		defer r.s.mu.Unlock()
		if old.turn.Cut || r.s.output != old || r.primary.Load() != 0 {
			t.Fatalf("low-energy bystander interrupted or generated: cut=%v primary=%d", old.turn.Cut, r.primary.Load())
		}
	})

	t.Run("anchor_locks_on_non_overlapped_turn_blocks_guest2_and_allows_short_command", func(t *testing.T) {
		r := newAdmissionRig(t, func(s *Session) {
			s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
			s.cfg.Speaker = &speakerlive.Config{}
			s.speaker = &speakerCaptureObserver{accept: true}
		})
		// 1. A turn with no provider span is incomplete: it is still answered, but
		// it must not lock the anchor. Length-based anchoring is covered by
		// TestSpeakerShortFirstTurnStillLocksTheAnchor, which supplies the span.
		r.event(t, "input_audio_buffer.speech_started", "short-hi", map[string]any{"audio_start_ms": 0})
		r.preview(t, "short-hi", "text", "你好")
		r.event(t, "input_audio_buffer.speech_stopped", "short-hi", map[string]any{"audio_end_ms": 800})
		r.final(t, "short-hi", "你好")
		_ = r.expectGenerated(t)
		r.sync(t)
		r.s.mu.Lock()
		if r.s.speakerAnchor != "" {
			r.s.mu.Unlock()
			t.Fatalf("short turn locked speakerAnchor=%q, want empty", r.s.speakerAnchor)
		}
		r.s.output.turn.Cut = true
		r.s.output = nil
		r.s.mu.Unlock()

		// 2. Non-overlapped >=1.5s turn observed as guest_1 locks speakerAnchor = "guest_1".
		r.event(t, "input_audio_buffer.speech_started", "primary-turn", map[string]any{"audio_start_ms": 800})
		r.preview(t, "primary-turn", "text", "给我讲个")
		r.event(t, "input_audio_buffer.speech_stopped", "primary-turn", map[string]any{"audio_end_ms": 2400})
		r.sync(t)
		r.s.speakerResult(speakerlive.Result{ID: 2, Start: 12800, End: 38400, State: "temporary", Label: "guest_1", Reason: "candidate", AudioMS: 1600})
		r.final(t, "primary-turn", "给我讲个西湖的故事")
		_ = r.expectGenerated(t)
		r.sync(t)
		r.s.mu.Lock()
		if r.s.speakerAnchor != "guest_1" {
			r.s.mu.Unlock()
			t.Fatalf("speakerAnchor=%q, want guest_1", r.s.speakerAnchor)
		}
		r.s.mu.Unlock()

		// 3. While playing, bystander guest_2 speaks and must be rejected without cutting output.
		old := echoOutput(t, r, "西湖边上有一座雷峰塔，风景特别好。", 15)
		if err := r.s.receiveReceipt(echoReceipt(old, 12960)); err != nil {
			t.Fatal(err)
		}
		beforePrimary := r.primary.Load()
		r.event(t, "input_audio_buffer.speech_started", "bystander-guest2", map[string]any{"audio_start_ms": 2400})
		r.event(t, "input_audio_buffer.speech_stopped", "bystander-guest2", map[string]any{"audio_end_ms": 3950})
		r.sync(t)
		r.s.speakerResult(speakerlive.Result{ID: 4, Start: 38400, End: 63200, State: "temporary", Label: "guest_2", Reason: "candidate", AudioMS: 1550})
		r.final(t, "bystander-guest2", "今晚我们吃什么饭")
		r.sync(t)
		r.s.mu.Lock()
		if old.turn.Cut || r.s.output != old || r.primary.Load() != beforePrimary {
			r.s.mu.Unlock()
			t.Fatalf("bystander guest_2 interrupted or generated: cut=%v", old.turn.Cut)
		}
		r.s.mu.Unlock()

		// 4. Short near-field barge-in (<1.5s, too_short) while playing is allowed to interrupt.
		r.event(t, "input_audio_buffer.speech_started", "short-barge", map[string]any{"audio_start_ms": 3500})
		r.event(t, "input_audio_buffer.speech_stopped", "short-barge", map[string]any{"audio_end_ms": 3950})
		r.final(t, "short-barge", "换个故事吧")
		r.sync(t)
		r.s.mu.Lock()
		cut := old.turn.Cut
		old.turn.MarkDrainDone()
		r.s.mu.Unlock()
		if !cut {
			t.Fatal("near-field short command failed to interrupt")
		}
		_ = r.expectGenerated(t)
	})

	t.Run("idle_guest2_full_sentence_generates", func(t *testing.T) {
		r := newAdmissionRig(t, func(s *Session) {
			s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
			s.cfg.Speaker = &speakerlive.Config{}
			s.speaker = &speakerCaptureObserver{accept: true}
		})
		// Lock the anchor as guest_1 via a non-overlapped >=1.5s turn.
		r.event(t, "input_audio_buffer.speech_started", "primary", map[string]any{"audio_start_ms": 0})
		r.preview(t, "primary", "text", "给我讲个")
		r.event(t, "input_audio_buffer.speech_stopped", "primary", map[string]any{"audio_end_ms": 2400})
		r.sync(t)
		r.s.speakerResult(speakerlive.Result{ID: r.inputID(t), Start: 0, End: 38400, State: "temporary", Label: "guest_1", Reason: "candidate", AudioMS: 2400})
		r.final(t, "primary", "给我讲个西湖的故事")
		_ = r.expectGenerated(t)
		r.sync(t)
		r.s.mu.Lock()
		if r.s.speakerAnchor != "guest_1" {
			r.s.mu.Unlock()
			t.Fatalf("speakerAnchor=%q, want guest_1", r.s.speakerAnchor)
		}
		// End the reply so the session is idle: no playing output.
		r.s.output = nil
		r.s.mu.Unlock()

		// An idle full guest_2 sentence must generate, not be silently dropped.
		r.event(t, "input_audio_buffer.speech_started", "idle-guest2", map[string]any{"audio_start_ms": 2400})
		r.preview(t, "idle-guest2", "text", "今晚我们")
		r.event(t, "input_audio_buffer.speech_stopped", "idle-guest2", map[string]any{"audio_end_ms": 4000})
		r.sync(t)
		r.s.speakerResult(speakerlive.Result{ID: r.inputID(t), Start: 38400, End: 64000, State: "temporary", Label: "guest_2", Reason: "candidate", AudioMS: 1600})
		r.final(t, "idle-guest2", "今晚我们吃什么饭")
		_ = r.expectGenerated(t)
	})

	t.Run("capture_opened_on_pending_turn_then_that_turn_plays_blocks_guest2", func(t *testing.T) {
		r := newAdmissionRig(t, func(s *Session) {
			s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
			s.cfg.Speaker = &speakerlive.Config{}
			s.speaker = &speakerCaptureObserver{accept: true}
		})
		// Lock anchor guest_1.
		r.event(t, "input_audio_buffer.speech_started", "primary", map[string]any{"audio_start_ms": 0})
		r.preview(t, "primary", "text", "给我讲个")
		r.event(t, "input_audio_buffer.speech_stopped", "primary", map[string]any{"audio_end_ms": 2400})
		r.sync(t)
		r.s.speakerResult(speakerlive.Result{ID: r.inputID(t), Start: 0, End: 38400, State: "temporary", Label: "guest_1", Reason: "candidate", AudioMS: 2400})
		r.final(t, "primary", "给我讲个西湖的故事")
		_ = r.expectGenerated(t)
		r.sync(t)
		r.s.mu.Lock()
		r.s.output = nil
		r.s.mu.Unlock()

		// A reply turn exists but has not played yet.
		old := r.s.addTurn()
		r.s.mu.Lock()
		old.turn.Generated = "西湖边上有一座雷峰塔，风景特别好。"
		old.turn.Begun = true
		_ = r.s.sendLocked(map[string]any{"type": "begin", "id": old.turn.ID})
		r.s.mu.Unlock()

		// guest_2 opens against that still-silent turn (overlapped=false).
		r.event(t, "input_audio_buffer.speech_started", "guest2", map[string]any{"audio_start_ms": 2400})
		r.sync(t)
		guestID := r.inputID(t)

		// The same turn then starts playing; playbackSeen must latch it.
		for range 15 {
			if ok, err := r.s.binary(old, make([]byte, 2880)); err != nil || !ok {
				t.Fatalf("release opening audio: %v", err)
			}
		}

		// guest_2 preview observes playback, latches playbackSeen, and must hold
		// the cut (awaiting_speaker_check) instead of cutting the playing turn.
		r.preview(t, "guest2", "text", "今晚我们")
		r.sync(t)
		r.s.mu.Lock()
		if old.turn.Cut {
			r.s.mu.Unlock()
			t.Fatal("preview cut the now-playing turn before the speaker verdict")
		}
		r.s.mu.Unlock()

		// guest_2 speaks the full sentence; the latched playback must block it.
		r.event(t, "input_audio_buffer.speech_stopped", "guest2", map[string]any{"audio_end_ms": 4000})
		r.sync(t)
		r.s.speakerResult(speakerlive.Result{ID: guestID, Start: 38400, End: 64000, State: "temporary", Label: "guest_2", Reason: "candidate", AudioMS: 1600})
		r.s.mu.Lock()
		before := r.primary.Load()
		histories := len(r.s.history)
		r.s.mu.Unlock()
		r.final(t, "guest2", "今晚我们吃什么饭")
		r.sync(t)
		r.assertRejectedState(t, old, histories)
		r.s.mu.Lock()
		cut := old.turn.Cut
		r.s.mu.Unlock()
		if cut {
			t.Fatal("crossing guest_2 cut the playing turn")
		}
		if got := r.primary.Load(); got != before {
			t.Fatalf("crossing guest_2 generated after playback was seen: primary=%d want=%d", got, before)
		}
	})

	t.Run("capture_opened_on_pending_turn_without_preview_blocks_guest2", func(t *testing.T) {
		r := newAdmissionRig(t, func(s *Session) {
			s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
			s.cfg.Speaker = &speakerlive.Config{}
			s.speaker = &speakerCaptureObserver{accept: true}
		})
		// Lock anchor guest_1.
		r.event(t, "input_audio_buffer.speech_started", "primary", map[string]any{"audio_start_ms": 0})
		r.preview(t, "primary", "text", "给我讲个")
		r.event(t, "input_audio_buffer.speech_stopped", "primary", map[string]any{"audio_end_ms": 2400})
		r.sync(t)
		r.s.speakerResult(speakerlive.Result{ID: r.inputID(t), Start: 0, End: 38400, State: "temporary", Label: "guest_1", Reason: "candidate", AudioMS: 2400})
		r.final(t, "primary", "给我讲个西湖的故事")
		_ = r.expectGenerated(t)
		r.sync(t)
		r.s.mu.Lock()
		r.s.output = nil
		r.s.mu.Unlock()

		// A reply turn exists but has not played yet.
		old := r.s.addTurn()
		r.s.mu.Lock()
		old.turn.Generated = "西湖边上有一座雷峰塔，风景特别好。"
		old.turn.Begun = true
		_ = r.s.sendLocked(map[string]any{"type": "begin", "id": old.turn.ID})
		r.s.mu.Unlock()

		// guest_2 opens against that still-silent turn (overlapped=false).
		r.event(t, "input_audio_buffer.speech_started", "guest2", map[string]any{"audio_start_ms": 2400})
		r.sync(t)
		guestID := r.inputID(t)
		for range 15 {
			if ok, err := r.s.binary(old, make([]byte, 2880)); err != nil || !ok {
				t.Fatalf("release opening audio: %v", err)
			}
		}

		// No preview at all: only the finish path observes the playback, and it
		// must latch it just the same.
		r.event(t, "input_audio_buffer.speech_stopped", "guest2", map[string]any{"audio_end_ms": 4000})
		r.sync(t)
		r.s.speakerResult(speakerlive.Result{ID: guestID, Start: 38400, End: 64000, State: "temporary", Label: "guest_2", Reason: "candidate", AudioMS: 1600})
		r.s.mu.Lock()
		before := r.primary.Load()
		histories := len(r.s.history)
		r.s.mu.Unlock()
		r.final(t, "guest2", "今晚我们吃什么饭")
		r.sync(t)
		// The output still belongs to the playing turn and no new turn was
		// admitted: the only way to see this is that the finish path latched the
		// playback it observed. A rejected final also discards its input, which
		// separates "rejected" from "the final was never processed".
		r.assertRejectedState(t, old, histories)
		r.s.mu.Lock()
		cut := old.turn.Cut
		r.s.mu.Unlock()
		if cut {
			t.Fatal("finish-only rejection still cut the playing turn")
		}
		// Redundant with the state above, kept only to fail loudly if a future
		// change ever starts a reply somewhere other than activateTurnLocked.
		if got := r.primary.Load(); got != before {
			t.Fatalf("finish-only guest_2 generated: primary=%d want=%d", got, before)
		}
	})

	t.Run("guest2_opened_during_playback_still_blocked_after_playback_ends", func(t *testing.T) {
		r := newAdmissionRig(t, func(s *Session) {
			s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
			s.cfg.Speaker = &speakerlive.Config{}
			s.speaker = &speakerCaptureObserver{accept: true}
		})
		// Lock anchor guest_1.
		r.event(t, "input_audio_buffer.speech_started", "primary", map[string]any{"audio_start_ms": 0})
		r.preview(t, "primary", "text", "给我讲个")
		r.event(t, "input_audio_buffer.speech_stopped", "primary", map[string]any{"audio_end_ms": 2400})
		r.sync(t)
		r.s.speakerResult(speakerlive.Result{ID: r.inputID(t), Start: 0, End: 38400, State: "temporary", Label: "guest_1", Reason: "candidate", AudioMS: 2400})
		r.final(t, "primary", "给我讲个西湖的故事")
		_ = r.expectGenerated(t)
		r.sync(t)
		r.s.mu.Lock()
		r.s.output = nil
		r.s.mu.Unlock()

		// Playback begins; guest_2 opens while playing (overlapped=true), then
		// playback ends before the final transcript. The overlap still blocks.
		old := echoOutput(t, r, "西湖边上有一座雷峰塔，风景特别好。", 15)
		if err := r.s.receiveReceipt(echoReceipt(old, 12960)); err != nil {
			t.Fatal(err)
		}
		r.event(t, "input_audio_buffer.speech_started", "guest2", map[string]any{"audio_start_ms": 2400})
		r.sync(t)
		guestID := r.inputID(t)
		r.s.mu.Lock()
		r.s.output = nil
		r.s.mu.Unlock()
		r.event(t, "input_audio_buffer.speech_stopped", "guest2", map[string]any{"audio_end_ms": 4000})
		r.sync(t)
		r.s.speakerResult(speakerlive.Result{ID: guestID, Start: 38400, End: 64000, State: "temporary", Label: "guest_2", Reason: "candidate", AudioMS: 1600})
		r.s.mu.Lock()
		before := r.primary.Load()
		histories := len(r.s.history)
		r.s.mu.Unlock()
		r.final(t, "guest2", "今晚我们吃什么饭")
		r.sync(t)
		r.assertRejectedState(t, nil, histories)
		if got := r.primary.Load(); got != before {
			t.Fatalf("overlap-opened guest_2 generated after playback ended: primary=%d want=%d", got, before)
		}
	})
}

// A bystander's streamed preview must not cut playback before the speaker
// verdict lands. The provider pushes preview text as soon as it hears speech,
// while VAD seals the sentence and the observer reports a label seconds later.
func TestSpeakerBystanderPreviewDoesNotCutPlayback(t *testing.T) {
	r := newAdmissionRig(t, func(s *Session) {
		s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
		s.cfg.Speaker = &speakerlive.Config{}
		s.speaker = &speakerCaptureObserver{accept: true}
		s.speakerAnchor = "guest_1"
	})
	old := echoOutput(t, r, "西湖边上有一座雷峰塔，风景特别好。", 15)
	if err := r.s.receiveReceipt(echoReceipt(old, 12960)); err != nil {
		t.Fatal(err)
	}
	// The nearby phone video starts talking and the provider streams a preview
	// while the robot is still playing.
	r.event(t, "input_audio_buffer.speech_started", "guest2", map[string]any{"audio_start_ms": 2400})
	r.preview(t, "guest2", "text", "旁边手机视频里的人在讲广告")
	r.sync(t)
	r.s.mu.Lock()
	cut := old.turn.Cut
	r.s.mu.Unlock()
	if cut {
		t.Fatal("bystander preview cut playback before the speaker verdict")
	}
	// VAD seals the sentence, the observer reports guest_2, and the final
	// transcript must be rejected without ever cutting the playing turn.
	r.event(t, "input_audio_buffer.speech_stopped", "guest2", map[string]any{"audio_end_ms": 6400})
	r.sync(t)
	r.s.speakerResult(speakerlive.Result{ID: r.inputID(t), Start: 38400, End: 102400, State: "temporary", Label: "guest_2", Reason: "candidate", AudioMS: 4000})
	before := r.primary.Load()
	r.final(t, "guest2", "旁边手机视频里的人在讲广告")
	r.sync(t)
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if old.turn.Cut || r.s.output != old || r.primary.Load() != before {
		t.Fatalf("bystander cut or generated: cut=%v primary=%d", old.turn.Cut, r.primary.Load())
	}
}

// A client-initiated transport close ends the session. Teardown races from
// generation, interrupt and device-control goroutines must not relabel it as a
// session error, which is what produced a misleading session_error record.
func TestTransportCloseSuppressesLateSessionFailure(t *testing.T) {
	r := newAdmissionRig(t)
	r.s.closeTransport()
	r.s.fail()
	if got := r.s.terminalFailure(); got != "" {
		t.Fatalf("late failure after transport close = %q, want empty", got)
	}
}

// The final transcript must wait for an already-requested speaker verdict, so a
// bystander is rejected instead of failing open, while a slow observer cannot
// hold the turn forever.
func TestSpeakerVerdictGateOnFinalTranscript(t *testing.T) {
	rig := func(t *testing.T) (*admissionRig, *liveTurn) {
		t.Helper()
		r := newAdmissionRig(t, func(s *Session) {
			s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
			s.cfg.Speaker = &speakerlive.Config{}
			s.speaker = &speakerCaptureObserver{accept: true}
			s.speakerAnchor = "guest_1"
			s.providerEnd = 64000
		})
		old := echoOutput(t, r, "西湖边上有一座雷峰塔，风景特别好。", 15)
		if err := r.s.receiveReceipt(echoReceipt(old, 12960)); err != nil {
			t.Fatal(err)
		}
		return r, old
	}
	startOverlapping := func(t *testing.T, r *admissionRig) {
		t.Helper()
		r.event(t, "input_audio_buffer.speech_started", "guest", map[string]any{"audio_start_ms": 2400})
		r.preview(t, "guest", "text", "旁边手机视频里的人在讲广告")
		r.event(t, "input_audio_buffer.speech_stopped", "guest", map[string]any{"audio_end_ms": 4000})
		r.sync(t)
	}

	t.Run("bystander_verdict_waited_and_rejected", func(t *testing.T) {
		r, old := rig(t)
		startOverlapping(t, r)
		id := r.inputID(t)
		go func() {
			time.Sleep(100 * time.Millisecond)
			r.s.speakerResult(speakerlive.Result{ID: id, Start: 38400, End: 64000, State: "temporary", Label: "guest_2", Reason: "candidate", AudioMS: 1600})
		}()
		begin := time.Now()
		r.final(t, "guest", "旁边手机视频里的人在讲广告")
		r.sync(t)
		elapsed := time.Since(begin)
		if elapsed < 80*time.Millisecond || elapsed > 300*time.Millisecond {
			t.Fatalf("final waited %v, want the verdict at about 100ms", elapsed)
		}
		r.s.mu.Lock()
		defer r.s.mu.Unlock()
		if old.turn.Cut || r.s.output != old || r.primary.Load() != 0 {
			t.Fatalf("bystander cut or generated: cut=%v primary=%d", old.turn.Cut, r.primary.Load())
		}
	})

	t.Run("primary_verdict_waited_then_interrupts", func(t *testing.T) {
		r, old := rig(t)
		startOverlapping(t, r)
		id := r.inputID(t)
		go func() {
			time.Sleep(100 * time.Millisecond)
			r.s.speakerResult(speakerlive.Result{ID: id, Start: 38400, End: 64000, State: "temporary", Label: "guest_1", Reason: "candidate", AudioMS: 1600})
		}()
		begin := time.Now()
		r.final(t, "guest", "等等，换个故事吧")
		r.sync(t)
		elapsed := time.Since(begin)
		if elapsed < 80*time.Millisecond || elapsed > 300*time.Millisecond {
			t.Fatalf("final waited %v, want the verdict at about 100ms", elapsed)
		}
		r.s.mu.Lock()
		cut := old.turn.Cut
		old.turn.MarkDrainDone()
		r.s.mu.Unlock()
		if !cut {
			t.Fatal("anchored speaker failed to interrupt after its verdict")
		}
		_ = r.expectGenerated(t)
	})

	t.Run("missing_verdict_fails_open_after_the_bound", func(t *testing.T) {
		r, old := rig(t)
		startOverlapping(t, r)
		begin := time.Now()
		r.final(t, "guest", "等等，换个故事吧")
		r.sync(t)
		elapsed := time.Since(begin)
		if elapsed < speakerVerdictWait-50*time.Millisecond {
			t.Fatalf("final waited %v, want fail-open after about %v", elapsed, speakerVerdictWait)
		}
		r.s.mu.Lock()
		cut := old.turn.Cut
		old.turn.MarkDrainDone()
		r.s.mu.Unlock()
		if !cut {
			t.Fatal("missing verdict did not fail open to an interrupt")
		}
		_ = r.expectGenerated(t)
	})
}

// The session's first turn must consume its own verdict before the next speech
// item starts: a lose here moves speakerLatest and the late label is dropped,
// leaving the whole session without an anchor and therefore unfiltered.
func TestSpeakerFirstTurnConsumesItsVerdictBeforeTheNextItem(t *testing.T) {
	r := newAdmissionRig(t, func(s *Session) {
		s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
		s.cfg.Speaker = &speakerlive.Config{}
		s.speaker = &speakerCaptureObserver{accept: true}
		s.providerEnd = 64000
	})
	r.event(t, "input_audio_buffer.speech_started", "first", map[string]any{"audio_start_ms": 0})
	r.preview(t, "first", "text", "给我讲个西湖的故事")
	r.event(t, "input_audio_buffer.speech_stopped", "first", map[string]any{"audio_end_ms": 2400})
	r.sync(t)
	id := r.inputID(t)
	go func() {
		time.Sleep(100 * time.Millisecond)
		r.s.speakerResult(speakerlive.Result{ID: id, Start: 0, End: 38400, State: "temporary", Label: "guest_1", Reason: "candidate", AudioMS: 2400})
	}()
	r.final(t, "first", "给我讲个西湖的故事")
	// The next item opens while the label is still in flight.
	r.event(t, "input_audio_buffer.speech_started", "second", map[string]any{"audio_start_ms": 2400})
	r.sync(t)
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if r.s.speakerAnchor != "guest_1" {
		t.Fatalf("speakerAnchor=%q, want guest_1: the first verdict was dropped", r.s.speakerAnchor)
	}
}

// A short first turn is still the user introducing themselves: without an
// anchor, the session never filters anyone. It must reach the observer, and a
// short clip must never be used to reject someone.
func TestSpeakerShortFirstTurnStillLocksTheAnchor(t *testing.T) {
	observer := &speakerCaptureObserver{accept: true}
	r := newAdmissionRig(t, func(s *Session) {
		s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
		s.cfg.Speaker = &speakerlive.Config{}
		s.speaker = observer
		s.providerEnd = 64000
	})
	// 1.2 s, below the 1.5 s rejection threshold but long enough to identify.
	r.event(t, "input_audio_buffer.speech_started", "short", map[string]any{"audio_start_ms": 0})
	r.event(t, "input_audio_buffer.speech_stopped", "short", map[string]any{"audio_end_ms": 1200})
	r.sync(t)
	if len(observer.jobs) != 1 {
		t.Fatalf("short first turn offered %d observations, want 1", len(observer.jobs))
	}
	r.s.speakerResult(speakerlive.Result{ID: r.inputID(t), Start: 0, End: 19200, State: "temporary", Label: "guest_1", Reason: "candidate", AudioMS: 1200})
	r.final(t, "short", "介绍一下你自己")
	_ = r.expectGenerated(t)
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if r.s.speakerAnchor != "guest_1" {
		t.Fatalf("speakerAnchor=%q, want guest_1", r.s.speakerAnchor)
	}
}

// A short capture that overlaps robot playback is never an anchor candidate:
// it may contain the robot's own voice, and locking it would reject the real
// user for the rest of the session.
func TestShortOverlappedFirstTurnIsNotOffered(t *testing.T) {
	observer := &speakerCaptureObserver{accept: true}
	r := newAdmissionRig(t, func(s *Session) {
		s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
		s.cfg.Speaker = &speakerlive.Config{}
		s.speaker = observer
		s.providerEnd = 64000
	})
	old := echoOutput(t, r, "我正在给你讲一个故事，内容很长。", 15)
	if err := r.s.receiveReceipt(echoReceipt(old, 12960)); err != nil {
		t.Fatal(err)
	}
	// 1.2 s while the robot is still playing: long enough for a 0.8 s anchor
	// allowance, but overlapping, so it must not be offered at all.
	r.event(t, "input_audio_buffer.speech_started", "short-barge", map[string]any{"audio_start_ms": 2400})
	r.event(t, "input_audio_buffer.speech_stopped", "short-barge", map[string]any{"audio_end_ms": 3600})
	r.sync(t)
	if len(observer.jobs) != 0 {
		t.Fatalf("overlapping short capture offered %d observations, want 0", len(observer.jobs))
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if r.s.speakerAnchor != "" {
		t.Fatalf("speakerAnchor=%q, want empty", r.s.speakerAnchor)
	}
}

// A failed observer must never become an anchor candidate path.
func TestFailedObserverIsNeverAnAnchorCandidate(t *testing.T) {
	observer := &speakerCaptureObserver{accept: true}
	r := newAdmissionRig(t, func(s *Session) {
		s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
		s.cfg.Speaker = &speakerlive.Config{}
		s.speaker = observer
		s.speakerFailed = true
		s.providerEnd = 64000
	})
	r.event(t, "input_audio_buffer.speech_started", "first", map[string]any{"audio_start_ms": 0})
	r.event(t, "input_audio_buffer.speech_stopped", "first", map[string]any{"audio_end_ms": 1200})
	r.sync(t)
	if len(observer.jobs) != 0 {
		t.Fatalf("failed observer offered %d jobs, want 0", len(observer.jobs))
	}
}

// Production records keep the anonymous observation and the anchor lock so a
// session that never filtered anyone can be diagnosed afterwards.
func TestProductionRecordKeepsSpeakerObservations(t *testing.T) {
	observer := &speakerCaptureObserver{accept: true}
	r := newAdmissionRig(t, func(s *Session) {
		s.rec.memoryOnly = false
		s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
		s.cfg.Speaker = &speakerlive.Config{}
		s.speaker = observer
		s.ring = realtimestate.NewAudioRing(16000 * 5)
		_ = s.ring.Append(makeAmplitudePCM(16000*4, 1000))
		s.providerEnd = 64000
	})
	r.event(t, "input_audio_buffer.speech_started", "first", map[string]any{"audio_start_ms": 0})
	r.event(t, "input_audio_buffer.speech_stopped", "first", map[string]any{"audio_end_ms": 1200})
	r.sync(t)
	id := r.inputID(t)
	anc, fused, ref := 0.512, 0.604, 0.678
	r.s.speakerResult(speakerlive.Result{ID: id, Start: 0, End: 19200, State: "temporary", Label: "guest_1", Reason: "candidate", AudioMS: 1200, Score: 0.512, AnchorScore: &anc, FusedScore: &fused, RefScore: &ref})
	r.final(t, "first", "介绍一下你自己")
	_ = r.expectGenerated(t)

	raw, err := os.ReadFile(filepath.Join(r.s.rec.dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		if name, _ := e["event"].(string); name == "speaker_observation" || name == "speaker_anchor_locked" {
			found[name] = e
		}
	}
	obs, ok := found["speaker_observation"]
	if !ok {
		t.Fatal("speaker_observation missing from the production record")
	}
	assertKeys(t, obs, "at", "event", "id", "state", "label", "reason", "elapsed_ms", "score", "rms", "anchor_score", "fused_score", "ref_score")
	if obs["rms"] != 0.0305 || obs["anchor_score"] != 0.512 || obs["fused_score"] != 0.604 || obs["ref_score"] != 0.678 {
		t.Fatalf("unexpected diagnostic fields: %+v", obs)
	}
	lock, ok := found["speaker_anchor_locked"]
	if !ok {
		t.Fatal("speaker_anchor_locked missing from the production record")
	}
	assertKeys(t, lock, "at", "event", "id", "label", "audio_ms")
	if lock["label"] != "guest_1" {
		t.Fatalf("anchor label=%v, want guest_1", lock["label"])
	}
}

func assertKeys(t *testing.T, event map[string]any, want ...string) {
	t.Helper()
	if len(event) != len(want) {
		t.Fatalf("record keys %v, want %v", keysOf(event), want)
	}
	for _, k := range want {
		if _, ok := event[k]; !ok {
			t.Fatalf("record keys %v, want %v", keysOf(event), want)
		}
	}
}

func keysOf(event map[string]any) []string {
	out := make([]string, 0, len(event))
	for k := range event {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// While a reply turn is in flight (thinking, not yet playing), a locked anchor
// must keep bystander previews from cancelling the pending turn and wait for
// the speaker verdict before admitting the final transcript.
func TestSpeakerPendingTurnBlocksBystanderPreviewAndFinal(t *testing.T) {
	observer := &channelSpeakerObserver{jobs: make(chan speakerlive.Job, 2)}
	r := newAdmissionRig(t, func(s *Session) {
		s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
		s.cfg.Speaker = &speakerlive.Config{}
		s.speaker = observer
		s.speakerAnchor = "guest_1"
		s.providerEnd = 64000
	})
	old := r.s.addTurn()
	r.s.mu.Lock()
	old.turn.User = "给我讲个故事"
	r.s.mu.Unlock()

	r.event(t, "input_audio_buffer.speech_started", "pending-bystander", map[string]any{"audio_start_ms": 0})
	r.preview(t, "pending-bystander", "text", "视频带你手把手")
	r.sync(t)
	r.s.mu.Lock()
	if old.turn.Cut || r.s.output != old {
		r.s.mu.Unlock()
		t.Fatalf("bystander preview cancelled pending turn: cut=%v", old.turn.Cut)
	}
	r.s.mu.Unlock()

	r.event(t, "input_audio_buffer.speech_stopped", "pending-bystander", map[string]any{"audio_end_ms": 1600})
	job := <-observer.jobs
	go func() {
		time.Sleep(60 * time.Millisecond)
		r.s.speakerResult(speakerlive.Result{ID: job.ID, Start: job.Start, End: job.End, State: "temporary", Label: "guest_2", Reason: "candidate", AudioMS: 1600})
	}()
	before := r.primary.Load()
	r.final(t, "pending-bystander", "视频带你手把手来看")
	r.sync(t)
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if old.turn.Cut || r.s.output != old || r.primary.Load() != before {
		t.Fatalf("bystander cancelled or replaced pending turn: cut=%v primary=%d", old.turn.Cut, r.primary.Load())
	}
}

// Once an anchor is locked, playback-overlapping captures between 0.8 s and
// 1.5 s must be sent to the speaker observer, sub-0.8 s non-stop fragments
// must not cut playback, and explicit stop requests must still interrupt.
func TestSpeakerAnchoredPlaybackObserves08sClipAndBlocksShortNoise(t *testing.T) {
	t.Run("1200ms_bystander_is_observed_and_rejected", func(t *testing.T) {
		observer := &speakerCaptureObserver{accept: true}
		r := newAdmissionRig(t, func(s *Session) {
			s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
			s.cfg.Speaker = &speakerlive.Config{}
			s.speaker = observer
			s.speakerAnchor = "guest_1"
			s.providerEnd = 64000
		})
		old := echoOutput(t, r, "西湖边上有一座雷峰塔，风景特别好。", 15)
		if err := r.s.receiveReceipt(echoReceipt(old, 12960)); err != nil {
			t.Fatal(err)
		}
		r.event(t, "input_audio_buffer.speech_started", "mid-bystander", map[string]any{"audio_start_ms": 2000})
		r.event(t, "input_audio_buffer.speech_stopped", "mid-bystander", map[string]any{"audio_end_ms": 3200})
		r.sync(t)
		if len(observer.jobs) != 1 {
			t.Fatalf("1.2s anchored playback clip offered %d jobs, want 1", len(observer.jobs))
		}
		r.s.speakerResult(speakerlive.Result{ID: observer.jobs[0].ID, Start: observer.jobs[0].Start, End: observer.jobs[0].End, State: "temporary", Label: "guest_2", Reason: "candidate", AudioMS: 1200})
		before := r.primary.Load()
		r.preview(t, "mid-bystander", "text", "回复消息了")
		r.final(t, "mid-bystander", "回复消息了。")
		r.sync(t)
		r.s.mu.Lock()
		defer r.s.mu.Unlock()
		if old.turn.Cut || r.s.output != old || r.primary.Load() != before {
			t.Fatalf("1.2s bystander cut or generated: cut=%v primary=%d", old.turn.Cut, r.primary.Load())
		}
	})

	t.Run("1200ms_primary_is_observed_and_interrupts", func(t *testing.T) {
		observer := &speakerCaptureObserver{accept: true}
		r := newAdmissionRig(t, func(s *Session) {
			s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
			s.cfg.Speaker = &speakerlive.Config{}
			s.speaker = observer
			s.speakerAnchor = "guest_1"
			s.providerEnd = 64000
		})
		old := echoOutput(t, r, "西湖边上有一座雷峰塔，风景特别好。", 15)
		if err := r.s.receiveReceipt(echoReceipt(old, 12960)); err != nil {
			t.Fatal(err)
		}
		r.event(t, "input_audio_buffer.speech_started", "mid-primary", map[string]any{"audio_start_ms": 2000})
		r.event(t, "input_audio_buffer.speech_stopped", "mid-primary", map[string]any{"audio_end_ms": 3200})
		r.sync(t)
		if len(observer.jobs) != 1 {
			t.Fatalf("1.2s primary clip offered %d jobs, want 1", len(observer.jobs))
		}
		r.s.speakerResult(speakerlive.Result{ID: observer.jobs[0].ID, Start: observer.jobs[0].Start, End: observer.jobs[0].End, State: "temporary", Label: "guest_1", Reason: "candidate", AudioMS: 1200})
		r.final(t, "mid-primary", "换个故事吧")
		r.sync(t)
		r.s.mu.Lock()
		cut := old.turn.Cut
		old.turn.MarkDrainDone()
		r.s.mu.Unlock()
		if !cut {
			t.Fatal("1.2s primary speaker clip did not interrupt")
		}
		_ = r.expectGenerated(t)
	})

	t.Run("sub_800ms_non_stop_snippet_does_not_cut_playback", func(t *testing.T) {
		observer := &speakerCaptureObserver{accept: true}
		r := newAdmissionRig(t, func(s *Session) {
			s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
			s.cfg.Speaker = &speakerlive.Config{}
			s.speaker = observer
			s.speakerAnchor = "guest_1"
			s.providerEnd = 64000
		})
		old := echoOutput(t, r, "从前有只小狐狸，总爱在月光下追影子。", 15)
		if err := r.s.receiveReceipt(echoReceipt(old, 12960)); err != nil {
			t.Fatal(err)
		}
		before := r.primary.Load()
		r.event(t, "input_audio_buffer.speech_started", "tiny-noise", map[string]any{"audio_start_ms": 2000})
		r.event(t, "input_audio_buffer.speech_stopped", "tiny-noise", map[string]any{"audio_end_ms": 2680})
		r.preview(t, "tiny-noise", "text", "啊，我再。")
		r.final(t, "tiny-noise", "啊，我再。")
		r.sync(t)
		r.s.mu.Lock()
		defer r.s.mu.Unlock()
		if len(observer.jobs) != 0 {
			t.Fatalf("0.68s snippet offered %d jobs, want 0", len(observer.jobs))
		}
		if old.turn.Cut || r.s.output != old || r.primary.Load() != before {
			t.Fatalf("0.68s non-stop snippet cut or generated: cut=%v primary=%d", old.turn.Cut, r.primary.Load())
		}
	})

	t.Run("sub_800ms_explicit_stop_request_still_interrupts", func(t *testing.T) {
		observer := &speakerCaptureObserver{accept: true}
		r := newAdmissionRig(t, func(s *Session) {
			s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
			s.cfg.Speaker = &speakerlive.Config{}
			s.speaker = observer
			s.speakerAnchor = "guest_1"
			s.providerEnd = 64000
		})
		old := echoOutput(t, r, "从前有只小狐狸，总爱在月光下追影子。", 15)
		if err := r.s.receiveReceipt(echoReceipt(old, 12960)); err != nil {
			t.Fatal(err)
		}
		r.event(t, "input_audio_buffer.speech_started", "short-stop", map[string]any{"audio_start_ms": 2000})
		r.event(t, "input_audio_buffer.speech_stopped", "short-stop", map[string]any{"audio_end_ms": 2450})
		r.final(t, "short-stop", "换一个")
		r.sync(t)
		r.s.mu.Lock()
		cut := old.turn.Cut
		old.turn.MarkDrainDone()
		r.s.mu.Unlock()
		if !cut {
			t.Fatal("explicit stop_request under 0.8s failed to interrupt")
		}
		_ = r.expectGenerated(t)
	})

	t.Run("sub_800ms_stop_request_after_playbackSeen_still_interrupts", func(t *testing.T) {
		observer := &speakerCaptureObserver{accept: true}
		r := newAdmissionRig(t, func(s *Session) {
			s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
			s.cfg.Speaker = &speakerlive.Config{}
			s.speaker = observer
			s.speakerAnchor = "guest_1"
			s.providerEnd = 64000
		})
		old := r.s.addTurn()
		r.s.mu.Lock()
		old.turn.Generated = "从前有只小狐狸，总爱在月光下追影子。"
		old.turn.Begun = true
		_ = r.s.sendLocked(map[string]any{"type": "begin", "id": old.turn.ID})
		r.s.mu.Unlock()
		r.event(t, "input_audio_buffer.speech_started", "seen-stop", map[string]any{"audio_start_ms": 2000})
		r.sync(t)
		for range 15 {
			if ok, err := r.s.binary(old, make([]byte, 2880)); err != nil || !ok {
				t.Fatalf("release opening audio: %v", err)
			}
		}
		r.event(t, "input_audio_buffer.speech_stopped", "seen-stop", map[string]any{"audio_end_ms": 2450})
		r.final(t, "seen-stop", "停")
		r.sync(t)
		r.s.mu.Lock()
		cut := old.turn.Cut
		old.turn.MarkDrainDone()
		r.s.mu.Unlock()
		if !cut {
			t.Fatal("explicit stop_request with playbackSeen failed to interrupt")
		}
		_ = r.expectGenerated(t)
	})
}

// When an explicit stop_request preview has already interrupted playback, a
// subsequent speaker_mismatch verdict on that same capture must not silently
// drop the final transcript and leave the robot speechless (reproduces id=14).
func TestSpeakerPreviewStopRequestNotRejectedAtFinal(t *testing.T) {
	observer := &speakerCaptureObserver{accept: true}
	r := newAdmissionRig(t, func(s *Session) {
		s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
		s.cfg.Speaker = &speakerlive.Config{}
		s.speaker = observer
		s.speakerAnchor = "guest_1"
		s.providerEnd = 64000
	})
	old := echoOutput(t, r, "从前有只小狐狸，总爱在月光下追影子。", 15)
	if err := r.s.receiveReceipt(echoReceipt(old, 12960)); err != nil {
		t.Fatal(err)
	}
	r.event(t, "input_audio_buffer.speech_started", "stop-turn", map[string]any{"audio_start_ms": 1000})
	r.preview(t, "stop-turn", "text", "换一个")
	r.sync(t)
	r.s.mu.Lock()
	cutAtPreview := old.turn.Cut
	old.turn.MarkDrainDone()
	r.s.mu.Unlock()
	if !cutAtPreview {
		t.Fatal("stop_request preview did not interrupt playback")
	}
	r.event(t, "input_audio_buffer.speech_stopped", "stop-turn", map[string]any{"audio_end_ms": 2340})
	r.sync(t)
	if len(observer.jobs) != 1 {
		t.Fatalf("stop turn offered %d jobs, want 1", len(observer.jobs))
	}
	r.s.speakerResult(speakerlive.Result{ID: observer.jobs[0].ID, Start: observer.jobs[0].Start, End: observer.jobs[0].End, State: "temporary", Label: "guest_6", Reason: "candidate", AudioMS: 1340, Score: 0.535})
	r.final(t, "stop-turn", "换一个全新的故事")
	_ = r.expectGenerated(t)
}

// After the session anchor is locked, idle clips between 0.8 s and 1.5 s must
// still be observed so real short user utterances are scored rather than
// discarded as too_short.
func TestSpeakerIdleShortClipObservedAfterAnchorLock(t *testing.T) {
	observer := &speakerCaptureObserver{accept: true}
	r := newAdmissionRig(t, func(s *Session) {
		s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: "xiaozhi"}
		s.cfg.Speaker = &speakerlive.Config{}
		s.speaker = observer
		s.speakerAnchor = "guest_1"
		s.providerEnd = 64000
	})
	r.event(t, "input_audio_buffer.speech_started", "idle-short", map[string]any{"audio_start_ms": 0})
	r.event(t, "input_audio_buffer.speech_stopped", "idle-short", map[string]any{"audio_end_ms": 1280})
	r.sync(t)
	if len(observer.jobs) != 1 {
		t.Fatalf("anchored idle 1.28s clip offered %d jobs, want 1", len(observer.jobs))
	}
}
