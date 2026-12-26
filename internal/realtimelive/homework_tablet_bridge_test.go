//go:build tabletintegration

package realtimelive

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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

	path, err := filepath.Abs(filepath.Join(t.TempDir(), "receipts.json"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(panels)
	if err != nil || bytes.Contains(data, []byte("private-")) {
		t.Fatal("invalid or private tablet receipts")
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	const target = "Go tablet homework receipts"
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "--test", "--test-reporter=tap",
		"--test-name-pattern=^"+target+"$", "tests/tablet.test.ts")
	cmd.Dir = "../../web/miniprogram"
	cmd.Env = append(cmd.Environ(), "XIAOMAN_TABLET_RECEIPTS="+path, "XIAOMAN_STUDY_DIST=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("tablet page test failed: %v", err)
	}
	// Node may exit successfully even when no test matched or it was skipped.
	if !bytes.Contains(out, []byte("\nok 1 - "+target+"\n")) {
		t.Fatal("target tablet page test did not run to completion")
	}
}
