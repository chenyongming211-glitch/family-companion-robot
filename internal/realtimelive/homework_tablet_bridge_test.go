//go:build tabletintegration

package realtimelive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"familyrobot/internal/homework"
)

// Replay real tablet HTTP receipts through the built page. The image upload
// stays on the Go loopback server, and the model and playback are simulated.
func TestTabletHomeworkBridge(t *testing.T) {
	h := guidanceClient(t, "tablet")
	panels := []map[string]any{h.do(h.request("GET", "/homework", ""), 200)}
	var latest homework.Task
	grade := func(pending map[string]any, spoken string, answer homework.Analysis) {
		t.Helper()
		call := nextHomeworkCall(t, h.calls, pending["request_id"].(string))
		task, err := h.service().store.Current(h.scope)
		if err != nil || task.Ref != call.ref || task.Version != latest.Version+1 ||
			task.TaskID != hwTask || task.OralAnswer != spoken || task.OralCondition != "" ||
			task.Status != homework.Pending || pending["ref"] != homeworkRef(task.Ref) ||
			(spoken != "" && task.PhotoID != latest.PhotoID) {
			t.Fatal("grading request did not match the current photo and answer")
		}
		call.result <- answer
		h.play(h.speech())
		latest = h.playback(homework.Played)
		ready := h.waitStatus(homework.Ready)
		if latest.Ref != task.Ref || latest.Analysis != answer || ready["ref"] != pending["ref"] {
			t.Fatal("spoken hint and panel did not use the same check")
		}
		panels = append(panels, pending, ready)
	}
	answer := homeworkHint
	answer.Hint = "想想总数"
	grade(h.do(h.request("POST", "/homework", ""), 200), "", answer)
	const five = "private-我又改成每组五支了"
	for _, turn := range []struct{ item, text, value, verdict, hint string }{
		{"six", oralSix, "6", "correct", "结果正确"},
		{"five", five, "5", "incorrect", "再看一看组数"},
	} {
		answer.Answer, answer.Verdict, answer.Hint = turn.value, turn.verdict, turn.hint
		answer.KeyFacts, answer.Reason = "24÷4=6", "比较每组"+turn.value+"支和6支"
		grade(h.revision(turn.item, turn.text, homework.OralAnswer), turn.text, answer)
	}

	const question = "private-为什么？"
	h.ask("why", question)
	h.classify(question, "explain")
	material := h.checkExplanation(question, "")
	after, err := h.service().store.Current(h.scope)
	if err != nil || after.Ref != latest.Ref || after.OralAnswer != five || len(h.calls) != 0 ||
		len(after.FollowUps) != 1 || after.FollowUps[0] != question || material["answer"] != "5" ||
		material["verdict"] != "incorrect" || material["hint"] != answer.Hint ||
		material["reason"] != answer.Reason || material["key_facts"] != answer.KeyFacts {
		t.Fatal("follow-up rechecked the photo or used stale material")
	}
	h.disconnect()
	runTabletHomeworkPage(t, "Go tablet homework receipts", "XIAOMAN_TABLET_RECEIPTS", panels)
}

// Each camera trip starts a new tablet session. Replay the first session's
// requests against the second lease before the page replaces the photo.
func TestTabletHomeworkUpload(t *testing.T) {
	_, c, authority := tabletClients(t)
	scope, err := authority.resolve()
	if err != nil {
		t.Fatal(err)
	}
	photos := make([][]byte, 2)
	for i, gray := range []byte{0, 255} {
		img := image.NewGray(image.Rect(0, 0, 64, 64))
		for j := range img.Pix {
			img.Pix[j] = gray
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, nil); err != nil {
			t.Fatal(err)
		}
		photos[i] = buf.Bytes()
	}
	checks := make(chan homework.Task, 2)
	c.service().analyze = func(_ context.Context, store *homework.Store, owner homework.Scope, ref homework.Ref) (homework.Analysis, error) {
		task, err := store.Current(owner)
		if err != nil || owner != scope || task.Ref != ref || task.Status != homework.Pending ||
			task.OralAnswer != "" || task.OralCondition != "" {
			t.Error("analysis did not use the tablet's pending photo")
			return homework.Analysis{}, homework.ErrInvalidTask
		}
		select {
		case checks <- task:
		default:
			t.Error("unexpected extra tablet analysis")
			return homework.Analysis{}, homework.ErrInvalidTask
		}
		raw, err := store.Photo(owner, ref)
		if err != nil {
			return homework.Analysis{}, err
		}
		img, err := jpeg.Decode(bytes.NewReader(raw))
		if err != nil {
			return homework.Analysis{}, err
		}
		// Grade the stored image independently of request order and version.
		answer := homeworkHint
		switch red, _, _, _ := img.At(32, 32).RGBA(); red {
		case 0:
			answer.Hint = "想想总数"
		case 0xffff:
			answer.Answer, answer.Verdict, answer.Hint = "6", "correct", "结果正确"
		default:
			return homework.Analysis{}, homework.ErrInvalidPhoto
		}
		return answer, nil
	}
	live := c.app.TabletHandler(func(id string) bool { return id == c.id })
	handler := c.app.TabletHomeworkHandler()
	var calls sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("X-Tablet-ID")) != 0 {
			t.Error("unexpected tablet identity from page")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		r.Header.Set("X-Tablet-ID", c.id)
		if r.RequestURI == "/tablet/live" {
			// The first socket may close before TabletHandler releases its lease.
			calls.Lock()
			defer calls.Unlock()
			live.ServeHTTP(w, r)
			return
		}
		if r.RequestURI != "/api/tablet/homework" || len(r.Header.Values("Authorization")) != 1 ||
			r.Header.Get("Authorization") != "Bearer "+strings.Repeat("a", 64) {
			t.Error("unexpected tablet upload path or authorization")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		r.URL.Path = "/tablet/homework"
		r.Header.Del("Authorization")
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	runTabletHomeworkPage(t, "Go tablet homework upload", "XIAOMAN_TABLET_UPLOAD", map[string]any{
		"origin": server.URL, "photos": photos,
	})
	if len(checks) != 2 {
		t.Fatalf("got %d tablet analyses, want 2", len(checks))
	}
	first, revised := <-checks, <-checks
	if first.TaskID == "" || revised.TaskID != first.TaskID || first.Version != 1 || revised.Version != 2 ||
		first.PhotoID == "" || revised.PhotoID == "" || revised.PhotoID == first.PhotoID || revised.RequestID == first.RequestID {
		t.Fatal("retake did not replace the photo on the same task with a new request")
	}
	if _, err := c.service().store.Current(scope); !errors.Is(err, homework.ErrNotFound) {
		t.Fatal("tablet homework still present after clear")
	}
}

func runTabletHomeworkPage(t *testing.T, target, env string, fixture any) {
	t.Helper()
	path, err := filepath.Abs(filepath.Join(t.TempDir(), "fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(fixture)
	if err != nil || bytes.Contains(data, []byte("private-")) {
		t.Fatal("invalid or private tablet fixture")
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "--test", "--test-reporter=tap",
		"--test-name-pattern=^"+target+"$", "tests/tablet.test.ts")
	cmd.Dir = "../../web/miniprogram"
	cmd.Env = append(cmd.Environ(), env+"="+path, "XIAOMAN_STUDY_DIST=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("tablet page test failed: %v", err)
	}
	// Node may exit successfully even when no test matched or it was skipped.
	if !bytes.Contains(out, []byte("\nok 1 - "+target+"\n")) {
		t.Fatal("target tablet page test did not run to completion")
	}
}
