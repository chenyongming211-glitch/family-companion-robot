package realtimelive

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"familyrobot/internal/homework"
	"github.com/gorilla/websocket"
)

func TestHomeworkEchoFinalAfterPlayback(t *testing.T) {
	for _, tc := range []struct {
		name, final         string
		repeat, long, admit bool
	}{
		{name: "same", final: "先看分母"},
		{name: "normalized", final: "先看，分母。"},
		{name: "repeated_preview", final: "先看分母", repeat: true},
		{name: "revised", final: "先看分子", admit: true},
		{name: "extended", final: "先看分母为什么呀", admit: true},
		{name: "interrupt", final: "等等", admit: true},
		{name: "long", final: "先看分母", long: true, admit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ordinary := h.observeOrdinary()
			h.submit(homeworkHint)
			upstream := h.speech()
			for _, event := range []map[string]any{
				{"type": "response.created", "response": map[string]string{"id": "hint"}},
				{"type": "response.audio_transcript.done", "response_id": "hint", "transcript": "先看分母"},
				{"type": "response.audio.delta", "response_id": "hint", "delta": base64.StdEncoding.EncodeToString(make([]byte, 2880))},
			} {
				if err := upstream.WriteJSON(event); err != nil {
					t.Fatal(err)
				}
			}
			s := h.session
			id, sent := h.readAudio("packet")
			receipt := func(terminal string) {
				t.Helper()
				if err := s.receiveReceipt(map[string]any{"id": id, "completed": sent, "accepted": sent, "basis": "CoreAudio_dataPlayedBack", "terminal": terminal}); err != nil {
					t.Fatal(err)
				}
			}
			receipt("progress")
			item := map[string]any{"item_id": "echo"}
			if err := s.startInput(item); err != nil {
				t.Fatal(err)
			}
			length := 640
			if tc.long {
				length = 32002
			}
			s.mu.Lock()
			_ = s.ring.Append(make([]byte, length))
			old, p := s.output, s.lastInput
			s.mu.Unlock()
			preview := map[string]any{"item_id": "echo", "text": "先看", "stash": "分母"}
			if err := s.previewInput(preview); err != nil {
				t.Fatal(err)
			}
			if err := s.stopInput(item); err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			if p == nil || !p.matchedEchoPreview || p.hadPreview || !p.ended {
				t.Error("expected a held preview in the original capture")
			}
			s.mu.Unlock()

			// Finish actual model output and acknowledge all remaining Opus
			// packets before the listener supplies its final transcript.
			if err := upstream.WriteJSON(map[string]any{"type": "response.done", "response": map[string]string{"id": "hint", "status": "completed"}}); err != nil {
				t.Fatal(err)
			}
			for {
				kind, b, err := h.ws.ReadMessage()
				if err != nil {
					t.Fatal(err)
				}
				if kind == websocket.BinaryMessage {
					sent += 1440
					continue
				}
				event, err := decodeObject(b)
				if err != nil || event["type"] != "end" {
					t.Fatal("expected the hint to finish")
				}
				break
			}
			receipt("played")
			h.playback(homework.Played)
			s.mu.Lock()
			if !old.turn.PlaybackFinal || s.echoPCM != nil || len(old.homeworkOpening) != 0 {
				t.Error("playback retained private references")
			}
			s.mu.Unlock()
			if tc.repeat {
				if err := s.previewInput(preview); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.finishInput(map[string]any{"item_id": "echo", "transcript": tc.final}); err != nil {
				t.Fatal(err)
			}
			if tc.admit {
				// Echo admission precedes the homework classifier. Exercise
				// the ordinary branch without assuming its semantic decision.
				h.classify(tc.final, "ordinary")
				h.expectOrdinary(ordinary, tc.final)
			}
			s.mu.Lock()
			if !p.retired || s.lastInput != nil || p.homeworkEcho != nil {
				t.Error("capture did not retire")
			}
			if tc.admit {
				if len(s.history) != 2 || s.history[1].turn.User != tc.final {
					t.Error("independent input suppressed by stale echo")
				}
			} else if len(s.history) != 1 || s.output != old {
				t.Error("late echo promoted to ordinary input")
			}
			s.mu.Unlock()
			h.disconnect()
			events, err := os.ReadFile(filepath.Join(s.directory, "events.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(events, []byte(`"event":"user_text"`)) != tc.admit || (!tc.admit && bytes.Contains(events, []byte("先看分母"))) {
				t.Error("wrong private-text boundary in ordinary archive")
			}
		})
	}
}

func TestHomeworkEchoDigestExcludesOrdinaryPlayback(t *testing.T) {
	r := newEchoAdmissionRig(t)
	old := echoOutput(t, r, "先看分母", 12)
	if err := r.s.receiveReceipt(echoReceipt(old, 1440)); err != nil {
		t.Fatal(err)
	}
	r.start(t, "ordinary")
	r.preview(t, "ordinary", "text", "先看分母")
	r.sync(t)
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	p := r.s.lastInput
	if p == nil || !p.matchedEchoPreview || p.homeworkEcho != nil {
		t.Fatal("ordinary echo must not acquire a private digest")
	}
}
