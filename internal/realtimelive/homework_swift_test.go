//go:build swiftintegration

package realtimelive

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"familyrobot/internal/homework"
)

// Replay actual Mac HTTP receipts through the portable preview decision.
// The mocked provider does not get to choose any of the task or photo IDs.
func TestSwiftHomeworkPreview(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "homework-preview")
	build := exec.CommandContext(t.Context(), "swiftc", "-swift-version", "5", "-parse-as-library",
		"Homework.swift", "tests/HomeworkPreview.swift", "-o", bin)
	build.Dir = "../../tools/realtime-output-live"
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building Swift preview check: %v %s", err, out)
	}
	h := newHomeworkSpeechClient(t, "C", true)
	h.submit(homeworkHint)
	h.play(h.speech())
	h.playback(homework.Played)
	var input bytes.Buffer
	record := func(panel map[string]any) {
		if err := json.NewEncoder(&input).Encode(panel); err != nil {
			t.Fatal(err)
		}
	}
	record(h.waitStatus(homework.Ready))
	for _, turn := range []struct{ item, text, intent string }{
		{"answer", oralSix, "oral_answer"},
		{"again", "请按当前材料重算", homework.Recalculate},
	} {
		panel := h.revision(turn.item, turn.text, turn.intent)
		record(panel)
		call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
		answer := homeworkHint
		answer.Answer, answer.Verdict, answer.Hint = "6", "correct", "结果正确"
		call.result <- answer
		h.play(h.speech())
		h.playback(homework.Played)
		record(h.waitStatus(homework.Ready))
	}
	// Even an upload of identical bytes creates a fresh preview identity.
	current := h.waitStatus(homework.Ready)
	req := h.request("POST", "/homework", current["ref"].(string))
	req.Header.Set("X-Homework-Request", hwSecond)
	h.do(req, 200)
	// A pending draft still carries the previous ref. The first response
	// after its rejection must come from a fresh read, not the winning POST.
	stale := h.request("POST", "/homework", current["ref"].(string))
	stale.Header.Set("X-Homework-Request", "c3bd0b43-e6ff-4b11-9b88-000000000004")
	h.do(stale, 409)
	record(h.do(h.request("GET", "/homework", ""), 200))
	nextHomeworkCall(t, h.calls, hwSecond).result <- homeworkHint
	h.play(h.speech())
	h.playback(homework.Played)
	h.disconnect()
	cmd := exec.CommandContext(t.Context(), bin)
	cmd.Stdin = &input
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Swift preview check: %v %.160s", err, out)
	}
}

// Compile only the portable request/response code. Neither AppKit nor a Mac
// microphone is needed for this opt-in Linux contract test.
func TestSwiftHomeworkBridge(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "homework-client")
	build := exec.CommandContext(t.Context(), "swiftc", "-swift-version", "5", "-parse-as-library",
		"Homework.swift", "tests/HomeworkBridge.swift", "-o", bin)
	build.Dir = "../../tools/realtime-output-live"
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building Swift client: %v %s", err, out)
	}
	c := newHomeworkClient(t)
	var calls atomic.Int32
	c.app.homework.analyze = func(ctx context.Context, store *homework.Store, scope homework.Scope, ref homework.Ref) (homework.Analysis, error) {
		if ref.Version > 2 {
			<-ctx.Done()
			return homework.Analysis{}, ctx.Err()
		}
		calls.Add(1)
		// Base the test verdict on the submitted pixels. A new revision
		// number alone must not make a replay of the first image pass.
		data, err := store.Photo(scope, ref)
		if err != nil {
			return homework.Analysis{}, err
		}
		img, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil {
			return homework.Analysis{}, err
		}
		red, _, _, _ := img.At(0, 0).RGBA()
		verdict := homework.VerdictIncorrect
		if red > 0x7fff {
			verdict = homework.VerdictCorrect
		}
		return homework.Analysis{Problem: "test", Answer: "test", KeyFacts: "test", Reason: "test", Verdict: verdict, Hint: "想一想"}, nil
	}
	c.connect(true)
	var input strings.Builder
	for _, line := range []string{"ws" + strings.TrimPrefix(c.server.URL, "http") + "/live", c.id, c.key, c.sessionID} {
		input.WriteString(line + "\n")
	}
	for _, shade := range []byte{0, 255} {
		img := image.NewGray(image.Rect(0, 0, 64, 64))
		for i := range img.Pix {
			img.Pix[i] = shade
		}
		enc := base64.NewEncoder(base64.StdEncoding, &input)
		if err := jpeg.Encode(enc, img, nil); err != nil {
			t.Fatal(err)
		}
		if err := enc.Close(); err != nil {
			t.Fatal(err)
		}
		input.WriteByte('\n')
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Stdin = strings.NewReader(input.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Swift contract: %v %.160s", err, out)
	}
	c.disconnect()
	if n := calls.Load(); n != 2 {
		t.Fatalf("expected exactly two checks before changing the question, got %d", n)
	}
}
