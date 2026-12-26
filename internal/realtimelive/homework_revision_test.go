package realtimelive

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"familyrobot/internal/homework"
)

const oralSix = "private-我把这题改成每组六支了"

func (h *homeworkSpeechClient) revision(item, text, intent string) map[string]any {
	h.t.Helper()
	h.ask(item, text)
	h.classify(text, intent)
	if codes := strings.Join(h.statusFrames(), ","); codes != "listening,thinking,homework_changed,homework_idle" {
		h.t.Fatalf("expected one durable revision and silent handoff, got %s", codes)
	}
	panel := h.waitStatus(homework.Pending)
	if !homeworkID.MatchString(panel["request_id"].(string)) || panel["task_id"] != hwTask {
		h.t.Fatal("revision lost Mac UUID or task ID")
	}
	if raw, _ := json.Marshal(panel); bytes.Contains(raw, []byte("private-")) || len(h.requests) != 0 {
		h.t.Fatal("revision leaked material or raced its first hint with an acknowledgement")
	}
	return panel
}

func TestHomeworkRevisionSpokenCorrection(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	old := h.submit(homeworkHint)
	h.play(h.speech())
	h.playback(homework.Played)
	jpeg, err := h.app.homework.store.Photo(h.scope, old)
	if err != nil {
		t.Fatal(err)
	}
	panel := h.revision("answer", oralSix, "oral_answer")
	if panel["photo_id"] != old.Token {
		t.Error("spoken correction lost original photo identity")
	}
	if panel["answer_source"] != "oral" || panel["oral_condition"] != nil {
		t.Fatal("panel did not distinguish a spoken answer")
	}
	call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
	same, err := h.app.homework.store.Photo(h.scope, call.ref)
	if err != nil || !bytes.Equal(jpeg, same) || call.ref.Token == old.Token || call.ref.RequestID == old.RequestID ||
		call.ref.Version != old.Version+1 || panel["ref"] != homeworkRef(call.ref) {
		t.Fatal("revision did not preserve photo and rotate full reference")
	}
	got := homeworkHint
	got.Verdict, got.Answer, got.Hint = "correct", "6", "平均分对了"
	call.result <- got
	req, data := h.nextRequest()
	if len(data) != 2 || data["hint"] != got.Hint || data["verdict"] != "correct" || !strings.Contains(req.settings["instructions"].(string), "口述") {
		t.Fatal("revised hint missing source or included old material")
	}
	if !strings.Contains(req.settings["instructions"].(string), "只肯定结果") {
		t.Fatal("speech may praise an unspoken solution")
	}
	h.play(req.upstream)
	task := h.playback(homework.Played)
	if task.Ref != call.ref || task.Analysis != got || h.waitStatus(homework.Ready)["answer_source"] != "oral" {
		t.Fatal("spoken result not durable")
	}
	h.ask("why", "private-为什么")
	h.classify("private-为什么", "explain")
	req, data = h.nextRequest()
	if object(data["analysis"])["answer"] != "6" || !strings.Contains(req.settings["instructions"].(string), "口述") {
		t.Fatal("explanation did not use the spoken result and source")
	}
	h.play(req.upstream)
	h.disconnect()
	h.noPrivateRecords()
}

// The child first corrects the photographed answer, then changes it back
// to a wrong result. A follow-up must use the latest work, not the last
// correct answer, and must not start a new check.
func TestHomeworkRevisionNewestAnswer(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		t.Run(terminal, func(t *testing.T) {
			var h *homeworkSpeechClient
			if terminal == "tablet" {
				_, c, a := tabletClients(t)
				h = setupHomeworkSpeech(t, c, "C")
				c.connectTablet(true)
				h.session = c.app.activeHomeworkSession(c.id, c.sessionID)
				h.scope, _ = a.resolve()
				h.waitStatus("empty")
			} else {
				h = newHomeworkSpeechClient(t, "C", true)
			}
			first := h.submit(homeworkHint)
			h.play(h.speech())
			h.playback(homework.Played)

			const eight = "private-我又改成每组八支了"
			for i, turn := range []struct{ item, text, intent, wantOral, answer, verdict, hint string }{
				{"six", oralSix, homework.OralAnswer, oralSix, "6", "correct", "结果正确"},
				{"eight", eight, homework.OralAnswer, eight, "8", "incorrect", "每组八支，四组一共多少支？"},
				{"redo", "private-请按刚才的答案重算", homework.Recalculate, eight, "8", "incorrect", "检查四组的总数。"},
			} {
				pending := h.revision(turn.item, turn.text, turn.intent)
				job := nextHomeworkCall(t, h.calls, pending["request_id"].(string))
				current, err := h.service().store.Current(h.scope)
				if err != nil || current.Ref != job.ref || current.Version != first.Version+uint64(i)+1 ||
					current.OralAnswer != turn.wantOral || current.Analysis != (homework.Analysis{}) ||
					len(current.FollowUps) != 0 || pending["photo_id"] != first.Token || pending["answer_source"] != "oral" {
					t.Fatalf("%s: wrong material before grading", turn.item)
				}
				answer := homeworkHint
				answer.Answer, answer.Verdict, answer.Hint = turn.answer, turn.verdict, turn.hint
				answer.KeyFacts = "24÷4=6"
				answer.Reason = "比较每组" + turn.answer + "支和6支"
				job.result <- answer
				h.play(h.speech())
				h.playback(homework.Played)
				ready := h.waitStatus(homework.Ready)
				if ready["ref"] != pending["ref"] || ready["answer_source"] != "oral" ||
					ready["verdict"] != turn.verdict || ready["hint"] != turn.hint || ready["photo_id"] != first.Token {
					t.Fatalf("%s: stale panel", turn.item)
				}
				question := "private-为什么" + turn.answer + "支是这个判断？"
				h.ask("why-"+turn.item, question)
				h.classify(question, "explain")
				ws, data := h.privateReply()
				material := object(data["analysis"])
				if data["question"] != question || material["answer"] != turn.answer || material["verdict"] != turn.verdict ||
					material["hint"] != turn.hint || material["reason"] != answer.Reason || material["key_facts"] != answer.KeyFacts {
					t.Fatalf("%s: explanation did not use current answer and arithmetic", turn.item)
				}
				h.play(ws)
				after, err := h.service().store.Current(h.scope)
				if err != nil || after.Ref != job.ref || len(h.calls) != 0 || len(after.FollowUps) != 1 || after.FollowUps[0] != question {
					t.Fatalf("%s: follow-up retried analysis or mixed versions", turn.item)
				}
			}
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkRevisionInFlight(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	h.do(h.request("POST", "/homework", ""), 200)
	old := nextHomeworkCall(t, h.calls, hwFirst)
	panel := h.revision("correction", oralSix, "oral_answer")
	if old.ctx.Err() == nil {
		t.Fatal("initial job was not canceled")
	}
	h.final("correction", oralSix)
	old.result <- homeworkHint
	current := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
	h.ask("same", oralSix)
	h.classify(oralSix, "oral_answer")
	if codes := strings.Join(h.statusFrames(), ","); codes != "listening,thinking,homework_idle" || current.ctx.Err() != nil || len(h.requests) != 0 {
		t.Fatal("duplicate in flight started another job or reply")
	}
	h.capture("waiting")
	current.result <- homeworkHint
	h.waitStatus("ready")
	h.final("waiting", "private-请按现在的材料重算")
	h.classify("private-请按现在的材料重算", "recalculate")
	if codes := strings.Join(h.statusFrames(), ","); codes != "listening,thinking,homework_idle" {
		t.Fatal("late final launched a second check after the in-flight result arrived")
	}
	h.play(h.speech())
	task := h.playback(homework.Played)
	if task.Ref != current.ref || task.Version != 2 || len(h.calls) > 0 || len(h.requests) > 0 {
		t.Fatal("stale completion, duplicate analysis or duplicate speech")
	}
	h.disconnect()
	h.noPrivateRecords()
}

// A provider split can straddle the instant the visual worker finishes.
// The child's original request must not turn into a second paid check.
func TestHomeworkRevisionSplitAcrossCompletion(t *testing.T) {
	const prefix = "private-请按原来的材料"
	const retry = prefix + "再检查一下"
	const restart = retry + "吧"
	for _, terminal := range []string{"mac", "tablet"} {
		for _, tc := range []struct {
			name, first, tail, want, intent string
			third, dropFirst, newCheck      bool
		}{
			{"joined", prefix, "再检查一下", prefix + "，再检查一下", homework.Recalculate, false, false, false},
			{"breath", retry, "", retry, homework.Recalculate, false, false, false},
			{"two-tails", retry, "", retry, homework.Recalculate, true, false, false},
			{"middle-joined", prefix, "再检查一下", prefix + "，再检查一下", homework.Recalculate, true, false, false},
			{"new-answer", "private-这道题", "我改成每组六支了", "private-这道题，我改成每组六支了", homework.OralAnswer, false, false, true},
			{"discarded-preview", retry, "private-帮我重新算一遍", "private-帮我重新算一遍", homework.Recalculate, false, true, true},
			{"restart", retry, restart, restart, homework.Recalculate, false, false, true},
			{"middle-restart", retry, restart, restart, homework.Recalculate, true, false, true},
		} {
			t.Run(terminal+"/"+tc.name, func(t *testing.T) {
				h := guidanceClient(t, terminal)
				h.do(h.request("POST", "/homework", ""), 200)
				call := nextHomeworkCall(t, h.calls, hwFirst)
				preview := func(item, text string) {
					t.Helper()
					h.capture(item)
					if err := h.session.previewInput(map[string]any{"item_id": item, "text": text}); err != nil {
						t.Fatal(err)
					}
				}
				preview("first", tc.first)
				call.result <- homeworkHint
				h.waitStatus(homework.Ready)
				deadline := time.Now().Add(3 * time.Second)
				for h.service().pending.Load() != nil {
					if time.Now().After(deadline) {
						t.Fatal("visual worker did not finish")
					}
					runtime.Gosched()
				}

				if tc.third {
					preview("tail", "嗯")
				} else {
					h.capture("tail")
				}
				if !tc.dropFirst {
					h.final("first", tc.first)
				}
				if tc.third {
					h.capture("end")
				}
				h.final("tail", tc.tail)
				if tc.third {
					h.final("end", "")
				}
				h.classify(tc.want, tc.intent)
				codes := strings.Join(h.statusFrames(), ",")
				ref := call.ref
				if tc.newCheck {
					if !strings.Contains(codes, "homework_changed") {
						t.Fatal("new answer or independent retry was suppressed")
					}
					panel := h.waitStatus(homework.Pending)
					next := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
					current, err := h.service().store.Current(h.scope)
					if err != nil || current.Ref != next.ref || next.ref.Version != ref.Version+1 ||
						(tc.intent == homework.OralAnswer && current.OralAnswer != tc.want) {
						t.Fatal("new check did not use the child's latest request")
					}
					ref = next.ref
					next.result <- homeworkHint
				} else {
					current, err := h.service().store.Current(h.scope)
					if err != nil || current.Ref != ref || current.Status != homework.Ready ||
						strings.Contains(codes, "homework_changed") || !strings.Contains(codes, "homework_idle") {
						t.Fatalf("split pending request changed v%d to v%d (%s): %s", ref.Version, current.Version, current.Status, codes)
					}
				}
				h.play(h.speech())
				if h.playback(homework.Played).Ref != ref || len(h.calls) != 0 || len(h.requests) != 0 {
					t.Fatal("wrong version, duplicate analysis or speech")
				}
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

func TestHomeworkInsufficientSource(t *testing.T) {
	task := homework.Task{OralCondition: "private-补充条件", Analysis: homework.Analysis{Verdict: homework.VerdictInsufficient}}
	text := homeworkSource(task)
	if !strings.Contains(text, "口述条件") || strings.Contains(text, "照片上的答案") ||
		strings.Contains(text, "作答区空白") || strings.Contains(text, "private-") {
		t.Fatal("incomplete photo must not assume a visible answer or a blank")
	}
}

func TestHomeworkBlankThenOralAnswer(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		t.Run(terminal, func(t *testing.T) {
			var h *homeworkSpeechClient
			if terminal == "tablet" {
				_, c, a := tabletClients(t)
				h = setupHomeworkSpeech(t, c, "C")
				c.connectTablet(true)
				h.session = c.app.activeHomeworkSession(c.id, c.sessionID)
				h.scope, _ = a.resolve()
				c.waitStatus("empty")
			} else {
				h = newHomeworkSpeechClient(t, "C", true)
			}
			blank := homework.Analysis{Problem: "private-24支平分给4组", KeyFacts: "24÷4=6", Verdict: homework.VerdictUnanswered,
				Reason: "作答区空白", Hint: "private-可以先画几个圈？"}
			old := h.submit(blank)
			checkBlank := func(stage string, condition bool) {
				t.Helper()
				req, data := h.nextRequest()
				text := req.settings["instructions"].(string)
				if !strings.Contains(text, "作答区空白") || !strings.Contains(text, "不判对错") ||
					strings.Contains(text, "照片上的答案") || strings.Contains(text, "private-") ||
					strings.Contains(text, "口述条件") != condition {
					t.Errorf("%s: expected blank paper guidance without an invented answer", stage)
				}
				if stage == "explain" {
					if a := object(data["analysis"]); a["verdict"] != blank.Verdict || a["answer"] != "" {
						t.Fatal("follow-up changed blank analysis")
					}
				} else if len(data) != 2 || data["verdict"] != blank.Verdict || data["hint"] != blank.Hint {
					t.Fatal("first hint or repeat disclosed more than the hint and verdict")
				}
				h.play(req.upstream)
			}
			checkBlank("initial", false)
			h.playback(homework.Played)
			panel := h.revision("groups", "private-题目是分给四组，请再查一次", homework.OralCondition)
			nextHomeworkCall(t, h.calls, panel["request_id"].(string)).result <- blank
			checkBlank("condition", true)
			h.playback(homework.Played)
			panel = h.waitStatus(homework.Ready)
			if panel["verdict"] != blank.Verdict || panel["oral_condition"] != true || panel["answer_source"] != nil {
				t.Fatal("condition alone must not supply a student answer")
			}
			for _, intent := range []string{"repeat", "explain"} {
				h.ask(intent, "private-"+intent)
				h.classify("private-"+intent, intent)
				checkBlank(intent, true)
			}
			if len(h.calls) != 0 {
				t.Fatal("a blank worksheet hint was regraded")
			}
			panel = h.revision("answer", oralSix, homework.OralAnswer)
			if panel["answer_source"] != "oral" || panel["oral_condition"] != true || panel["photo_id"] != old.Token {
				t.Fatal("oral answer lost its original photo or condition")
			}
			correct := blank
			correct.Answer, correct.Verdict, correct.Reason, correct.Hint = "6", homework.VerdictCorrect, "答案相同", "每组的数量说对了"
			nextHomeworkCall(t, h.calls, panel["request_id"].(string)).result <- correct
			req, data := h.nextRequest()
			text := req.settings["instructions"].(string)
			if strings.Contains(text, "作答区空白") || !strings.Contains(text, "口述的新答案") ||
				data["verdict"] != correct.Verdict || data["hint"] != correct.Hint {
				t.Fatal("oral answer did not replace the blank hint")
			}
			h.play(req.upstream)
			h.playback(homework.Played)
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkRevisionRetake(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	retake := homework.Analysis{Verdict: "insufficient", Reason: "private-blur", Clarification: "请确认有几组"}
	old := h.submit(retake)
	h.play(h.expectSpeech(retake.Clarification))
	h.playback(homework.Played)
	h.ask("again", "private-请重算")
	h.classify("private-请重算", "recalculate")
	ws, data := h.privateReply()
	if data["clarification"] != retake.Clarification || h.waitStatus("retake")["ref"] != homeworkRef(old) {
		t.Fatal("recalculated known insufficient material or lost the clarification")
	}
	h.play(ws)
	condition := "private-补充是四组，帮我重新检查"
	panel := h.revision("groups", condition, "oral_condition")
	if panel["answer_source"] != nil || panel["oral_condition"] != true {
		t.Fatal("oral condition misrepresented as student answer")
	}
	call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
	call.result <- homeworkHint
	req, data := h.nextRequest()
	instructions := req.settings["instructions"].(string)
	if !strings.Contains(instructions, "口述条件") || !strings.Contains(instructions, "照片上的答案") || !strings.Contains(instructions, "不要重复确认") || data["hint"] != homeworkHint.Hint {
		t.Fatal("condition-only hint did not distinguish photo and oral source")
	}
	h.play(req.upstream)
	h.playback(homework.Played)
	panel = h.revision("correction", oralSix, "oral_answer")
	call = nextHomeworkCall(t, h.calls, panel["request_id"].(string))
	if panel["oral_condition"] != true || panel["answer_source"] != "oral" {
		t.Fatal("correction lost previous condition")
	}
	task, err := h.app.homework.store.Current(h.scope)
	if err != nil || task.OralAnswer != oralSix || task.OralCondition != condition {
		t.Fatal("wrong raw answer or condition")
	}
	call.result <- homeworkHint
	h.play(h.speech())
	h.playback(homework.Played)
	panel = h.revision("redo", "private-请按现有材料重新核算", "recalculate")
	call = nextHomeworkCall(t, h.calls, panel["request_id"].(string))
	if panel["answer_source"] != "oral" || panel["oral_condition"] != true {
		t.Fatal("pure recheck dropped oral material")
	}
	call.result <- homework.Analysis{} // Invalid provider output must remain a failure.
	if got := h.waitStatus("failed"); got["ref"] != homeworkRef(call.ref) || got["hint"] != nil {
		t.Fatal("failed recheck still showed the previous result")
	}
	h.disconnect()
	h.noPrivateRecords()
	h.connect(true)
	if got := h.waitStatus("failed"); got["ref"] != homeworkRef(call.ref) || len(h.calls) != 0 || len(h.requests) != 0 {
		t.Fatal("reconnect retried a failed check")
	}
}

func TestHomeworkRevisionScope(t *testing.T) {
	for _, action := range []string{"cancel", "replace", "revoke", "disconnect", "forged", "incomplete", "paper", "corrupt"} {
		t.Run(action, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ref := h.submit(homeworkHint)
			h.play(h.speech())
			h.playback(homework.Played)
			h.ask("old", oralSix)
			selector := h.selector(oralSix)
			switch action {
			case "cancel":
				h.do(h.request("POST", "/homework/cancel", homeworkRef(ref)), 200)
			case "replace":
				req := h.request("POST", "/homework", homeworkRef(ref))
				req.Header.Set("X-Homework-Request", hwSecond)
				h.do(req, 200)
				ref = nextHomeworkCall(t, h.calls, hwSecond).ref
			case "revoke":
				h.app.mu.Lock()
				h.app.leases[h.id].revoked = true
				h.app.mu.Unlock()
			case "disconnect":
				h.disconnect()
			case "corrupt":
				paths, err := filepath.Glob(filepath.Join(h.app.root, ".homework", "*.jpg"))
				if err != nil || len(paths) != 1 {
					t.Fatal("expected one stored JPEG")
				}
				if err := os.WriteFile(paths[0], []byte("corrupt"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			raw := `{"intent":"oral_answer"}`
			switch action {
			case "forged":
				raw = `{"intent":"oral_answer","answer":"forged","task_id":"other","ref":"other","url":"other"}`
			case "paper":
				raw = `{"intent":"resubmit"}`
			case "incomplete":
				raw = `{"intent":"clarify"}`
			}
			if action != "disconnect" {
				// Cancel and replace close the classifier socket themselves.
				if action != "cancel" && action != "replace" {
					h.decide(selector, raw, "completed")
				}
				h.waitInputRetired()
				switch action {
				case "forged", "paper", "incomplete":
					if h.session.homeworkTopic.Load().ref != ref || len(h.calls) != 0 {
						t.Fatal("unsafe or ambiguous input started rechecking")
					}
					req, input := h.nextRequest()
					if action == "paper" {
						if input["intent"] != "resubmit" || !strings.Contains(req.settings["instructions"].(string), "说出") {
							t.Fatal("paper-only change did not ask for an explicit answer or new photo")
						}
					} else if input["intent"] != "clarify" {
						t.Fatal("unsafe or ambiguous input was not clarified")
					}
					h.play(req.upstream)
				case "corrupt":
					if codes := strings.Join(h.statusFrames(), ","); codes != "listening,thinking,homework_changed,turn_failed" {
						t.Fatalf("corrupt photo did not produce an honest failure: %s", codes)
					}
					panel := h.do(h.request("GET", "/homework", ""), 200)
					if panel["status"] != "failed" || panel["hint"] != nil || h.session.homeworkTopic.Load().hasPhoto() {
						t.Fatal("tampered image still has a live hint or eligible topic")
					}
				}
				h.disconnect()
			}
			task, err := h.app.homework.store.Progress(h.scope)
			if err != nil || task.Ref != ref || len(h.calls) > 0 || len(h.requests) > 0 {
				t.Fatal("stale or incomplete input reached a provider or changed version")
			}
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkRevisionBothAndReplacement(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	h.submit(homeworkHint)
	_ = h.speech() // Claimed, generation still waiting for the first packet.
	old := h.session.homeworkTopic.Load()
	const both = "private-看不清的是四组。我改成每组六支了。"
	panel := h.revision("both", both, "oral_both")
	if panel["answer_source"] != "oral" || panel["oral_condition"] != true || old.announcement.Err() == nil {
		t.Fatal("combined materials lost a role or left old speech eligible")
	}
	call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
	task, err := h.app.homework.store.Current(h.scope)
	if err != nil || task.OralAnswer != both || task.OralCondition != both {
		t.Fatal("combined fields were rewritten")
	}
	second := h.revision("second", "private-我改成每组五支了", "oral_answer")
	if call.ctx.Err() == nil {
		t.Fatal("different spoken answer did not replace the in-flight job")
	}
	call.result <- homeworkHint
	newer := nextHomeworkCall(t, h.calls, second["request_id"].(string))
	task, err = h.app.homework.store.Current(h.scope)
	if err != nil || task.OralCondition != both || task.OralAnswer != "private-我改成每组五支了" || task.Version != 3 {
		t.Fatal("successive changes lost a condition or reused the superseded answer")
	}
	req := h.request("POST", "/homework", second["ref"].(string))
	req.Header.Set("X-Homework-Request", hwSecond)
	fresh := h.do(req, 200)
	if fresh["answer_source"] != nil || fresh["oral_condition"] != nil || newer.ctx.Err() == nil {
		t.Fatal("replacement photo kept the spoken material or worker")
	}
	newer.result <- homeworkHint
	upload := nextHomeworkCall(t, h.calls, hwSecond)
	upload.result <- homeworkHint
	h.play(h.speech())
	if h.playback(homework.Played).Ref != upload.ref || len(h.requests) > 0 {
		t.Fatal("old oral version spoke after replacement")
	}
	h.disconnect()
	h.noPrivateRecords()
}

func TestHomeworkRevisionPhotoOnly(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	first := homeworkHint
	first.Hint = "平均分，该用什么运算？"
	ref := h.submit(first)
	req, hint := h.nextRequest()
	instructions := req.settings["instructions"].(string)
	if hint["hint"] != first.Hint || !strings.Contains(instructions, "保留问句") || !strings.Contains(instructions, "不能回答") {
		t.Fatal("first hint may reveal the answer to its own question")
	}
	h.play(req.upstream)
	h.playback(homework.Played)
	panel := h.revision("again", "private-请按原图重新算一遍", "recalculate")
	if panel["photo_id"] != ref.Token {
		t.Error("recalculation lost original photo identity")
	}
	call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
	if call.ref.Version != ref.Version+1 || panel["answer_source"] != nil || panel["oral_condition"] != nil {
		t.Fatal("photo-only recheck invented oral material")
	}
	h.disconnect()
	h.noPrivateRecords()
	h.connect(true)
	h.session, h.scope = h.app.homeworkSession(h.request("GET", "/homework", ""))
	h.waitStatus(homework.Pending)
	call.result <- homeworkHint
	if got := h.waitStatus(homework.Ready); got["ref"] != homeworkRef(call.ref) || got["photo_id"] != ref.Token || len(h.calls) > 0 {
		t.Fatal("reconnect changed a pending revision")
	}
	h.ask("explain", "private-为什么")
	h.classify("private-为什么", "explain")
	ws, data := h.privateReply()
	if object(data["analysis"])["verdict"] != homeworkHint.Verdict {
		t.Fatal("reconnect replayed a first hint instead of reusing the result")
	}
	h.play(ws)
	h.disconnect()
	h.noPrivateRecords()
}

func TestHomeworkRevisionFailedAdmission(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	ref := h.submit(homeworkHint)
	_ = h.speech()
	topic := h.session.homeworkTopic.Load()
	tooLong := "private-" + strings.Repeat("六", 1025-len("private-"))
	h.ask("failed", tooLong)
	h.classify(tooLong, "oral_answer")
	if codes := strings.Join(h.statusFrames(), ","); codes != "listening,thinking,turn_failed" {
		t.Fatalf("failed admission announced a change: %s", codes)
	}
	if topic.announcement.Err() == nil || len(h.calls) > 0 || h.waitStatus("ready")["ref"] != homeworkRef(ref) {
		t.Fatal("rejected correction still allowed an obsolete first hint or changed the saved version")
	}
	h.disconnect()
	h.noPrivateRecords()
}

// A new input ID alone does not make the child's answer new. Once a
// check has finished, its hint or clarification is enough for a repeat.
func runRepeatedAnswer(t *testing.T, name, text string, check func(*testing.T, string, string, string)) {
	t.Helper()
	full := text + strings.Repeat("六", 1024-len([]rune(text)))
	for _, tc := range []struct{ suffix, original, repeat, recorded string }{
		{"exact", text, text, text},
		{"add-period", text, text + "。", text + "。"},
		{"drop-period", text + "。", text, text},
		{"over-limit", full, full + "。", full},
	} {
		t.Run(name+"/"+tc.suffix, func(t *testing.T) { check(t, tc.original, tc.repeat, tc.recorded) })
	}
}

func TestHomeworkRepeatedAnswerAfterGrading(t *testing.T) {
	const both = "private-是四组，我改成每组六支"
	ready := homeworkHint
	ready.Answer, ready.Verdict, ready.Hint = "6", homework.VerdictCorrect, "这次结果对了"
	retake := homework.Analysis{Verdict: homework.VerdictInsufficient, Reason: "private-blur", Clarification: "请确认总数是多少"}
	for _, terminal := range []string{"mac", "tablet"} {
		for _, tc := range []struct {
			kind, text, status string
			answer             homework.Analysis
		}{
			{homework.OralAnswer, oralSix, homework.Ready, ready},
			{homework.OralBoth, both, homework.Ready, ready},
			{homework.OralAnswer, oralSix, homework.Retake, retake},
			{homework.OralBoth, both, homework.Retake, retake},
		} {
			runRepeatedAnswer(t, terminal+"/"+tc.kind+"/"+tc.status, tc.text, func(t *testing.T, original, repeat, recorded string) {
				h := guidanceClient(t, terminal)
				first := h.submit(homeworkHint)
				h.play(h.speech())
				h.playback(homework.Played)
				panel := h.revision("answer", original, tc.kind)
				call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
				call.result <- tc.answer
				h.play(h.expectSpeech(tc.answer.Clarification))
				h.playback(homework.Played)

				h.ask("same", repeat)
				h.classify(repeat, tc.kind)
				h.waitInputRetired()
				task, err := h.service().store.Current(h.scope)
				if err != nil || task.Ref != call.ref || task.PhotoID != first.Token || task.Analysis != tc.answer || task.Playback != homework.Played ||
					task.OralAnswer != original || (tc.kind == homework.OralBoth && task.OralCondition != original) {
					t.Fatalf("could not verify the original completed check after a repeat: %v", err)
				}
				if len(task.FollowUps) != 1 {
					t.Fatalf("expected one follow-up after %s, got %d entries", tc.status, len(task.FollowUps))
				}
				if task.FollowUps[0] != recorded {
					t.Fatalf("saved follow-up content mismatch after %s", tc.status)
				}
				ws, data := h.privateReply()
				if len(data) != 2 || data["verdict"] != tc.answer.Verdict ||
					(tc.status == homework.Ready && data["hint"] != tc.answer.Hint) ||
					(tc.status == homework.Retake && data["clarification"] != tc.answer.Clarification) {
					t.Fatal("repeat did not use just the current hint or clarification")
				}
				h.play(ws)
				if h.waitStatus(tc.status)["ref"] != panel["ref"] || len(h.calls) != 0 {
					t.Fatal("repeat changed the worksheet or called the grader")
				}

				kind, text := homework.Recalculate, "private-请按原材料重算"
				if tc.status == homework.Retake {
					kind, text = homework.OralBoth, "private-总数是二十四，我改成每组八支"
				}
				next := h.revision("new", text, kind)
				job := nextHomeworkCall(t, h.calls, next["request_id"].(string))
				if job.ref.Version != 3 || next["photo_id"] != first.Token {
					t.Fatal("explicit recheck or new material lost the original photo")
				}
				job.result <- homeworkHint
				h.play(h.speech())
				h.playback(homework.Played)
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

// Capture began before grading finished. Even if the result wins the race
// with transcription, the one automatic hint must stay in charge.
func TestHomeworkRepeatedAnswerDuringGrading(t *testing.T) {
	const both = "private-是四组，我改成每组六支"
	for _, terminal := range []string{"mac", "tablet"} {
		for _, tc := range []struct {
			kind, text, timing string
		}{
			{homework.OralAnswer, oralSix, "pending"},
			{homework.OralBoth, both, "pending"},
			{homework.OralAnswer, oralSix, "late"},
			{homework.OralBoth, both, "late"},
		} {
			runRepeatedAnswer(t, terminal+"/"+tc.kind+"/"+tc.timing, tc.text, func(t *testing.T, original, repeat, _ string) {
				h := guidanceClient(t, terminal)
				h.submit(homeworkHint)
				h.play(h.speech())
				h.playback(homework.Played)
				panel := h.revision("answer", original, tc.kind)
				call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
				h.capture("during")
				if tc.timing == "late" {
					call.result <- homeworkHint
					h.waitStatus(homework.Ready)
				}
				h.final("during", repeat)
				h.classify(repeat, tc.kind)
				if codes := strings.Join(h.statusFrames(), ","); codes != "listening,thinking,homework_idle" {
					t.Fatal("repeat took over the first hint")
				}
				if tc.timing == "pending" {
					if call.ctx.Err() != nil {
						t.Fatal("repeat cancelled the ongoing check")
					}
					call.result <- homeworkHint
				}
				h.play(h.speech())
				task := h.playback(homework.Played)
				if task.Ref != call.ref || len(task.FollowUps) != 0 || len(h.calls) != 0 ||
					task.OralAnswer != original || (tc.kind == homework.OralBoth && task.OralCondition != original) {
					t.Fatal("repeat changed material, added a follow-up or started another check")
				}
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

func TestHomeworkRepeatedAnswerPercent(t *testing.T) {
	for _, sign := range []string{"%", "％"} {
		text := "50" + sign
		if !sameOralTranscript(text, text+"。") || !sameOralTranscript(text+"。", text) {
			t.Errorf("final full stop changed percentage %q", text)
		}
		if sameOralTranscript(text, "50。") || sameOralTranscript(text, "51"+sign+"。") ||
			sameOralTranscript(sign, sign+"。") || sameOralTranscript("字"+sign, "字"+sign+"。") {
			t.Errorf("ignored percentage change or punctuation after %q", sign)
		}
	}
}

func TestHomeworkRepeatedAnswerFollowUpLimit(t *testing.T) {
	h := guidanceClient(t, "mac")
	h.submit(homeworkHint)
	h.play(h.speech())
	h.playback(homework.Played)
	for _, size := range []int{1023, 1024} {
		original := strings.Repeat("六", size)
		panel := h.revision(homeworkRequestID(), original, homework.OralAnswer)
		call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
		call.result <- homeworkHint
		h.play(h.speech())
		h.playback(homework.Played)

		p := &pendingInput{homework: h.session.homeworkTopic.Load()}
		repeat := original + "。"
		want := repeat
		if size == 1024 {
			want = original
			// An ordinary follow-up has no verified oral-answer match.
			if _, err := h.session.resolveHomework(t.Context(), p, "repeat", repeat); err != homework.ErrInvalidQuestion {
				t.Fatalf("expected an overlong follow-up to fail, got %v", err)
			}
		}
		reply, err := h.session.resolveHomework(t.Context(), p, homework.OralAnswer, repeat)
		if err != nil || reply == nil || reply.question != repeat {
			t.Fatalf("lost the actual transcript for a %d-character answer: %v", size, err)
		}
		task, err := h.service().store.Current(h.scope)
		if err != nil || task.Ref != call.ref || len(task.FollowUps) != 1 || task.FollowUps[0] != want {
			t.Fatalf("wrong saved follow-up for a %d-character answer", size)
		}
	}
	h.disconnect()
}

// Each step differs from the previous one. Exercise the decision directly
// so punctuation-only input isn't filtered out before reaching it.
func TestHomeworkRepeatedAnswerBoundaries(t *testing.T) {
	h := guidanceClient(t, "mac")
	h.do(h.request("POST", "/homework", ""), 200)
	call := nextHomeworkCall(t, h.calls, hwFirst)
	for _, tc := range []struct{ kind, text string }{
		{homework.OralAnswer, "。"},
		{homework.OralBoth, "。"}, // Previously no condition.
		{homework.OralAnswer, "6"},
		{homework.OralAnswer, "6."},
		{homework.OralAnswer, "6.5"},
		{homework.OralAnswer, "65"},
		{homework.OralAnswer, "65支"},
		{homework.OralAnswer, "66支"},
		{homework.OralAnswer, "66支？"},
		{homework.OralAnswer, "66支？。"},
		{homework.OralAnswer, "66支。"},
		{homework.OralAnswer, "66支。。"},
		{homework.OralAnswer, "66。支。"},
		{homework.OralAnswer, "66支。"},
		{homework.OralBoth, "66支"}, // Same answer, different condition.
		{homework.OralCondition, "66支。"},
	} {
		p := &pendingInput{homework: h.session.homeworkTopic.Load()}
		p.homeworkPending = true
		reply, err := h.session.resolveHomework(t.Context(), p, tc.kind, tc.text)
		if err != nil || reply == nil || !reply.changed || call.ctx.Err() == nil {
			t.Fatalf("lost a distinct revision %s %q: %v", tc.kind, tc.text, err)
		}
		call.result <- homeworkHint
		call = nextHomeworkCall(t, h.calls, reply.topic.ref.RequestID)
	}
	// The answer and condition can have different original punctuation.
	p := &pendingInput{homework: h.session.homeworkTopic.Load()}
	reply, err := h.session.resolveHomework(t.Context(), p, homework.OralBoth, "66支。")
	if err != nil || reply == nil || reply.changed || !reply.silent || call.ctx.Err() != nil {
		t.Fatal("combined repeat replaced separately stored material")
	}
	call.result <- homeworkHint
	h.play(h.speech())
	if task := h.playback(homework.Played); task.OralAnswer != "66支" || task.OralCondition != "66支。" {
		t.Fatal("repeat rewrote the original punctuation")
	}
	h.disconnect()
}
