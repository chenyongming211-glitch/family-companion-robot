//go:build swiftintegration

package realtimelive

import (
	"bytes"
	"context"
	"encoding/base64"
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
