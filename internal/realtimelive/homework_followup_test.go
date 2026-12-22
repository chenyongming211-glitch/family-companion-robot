package realtimelive

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"familyrobot/internal/homework"
	"familyrobot/internal/speakerlive"
	"github.com/gorilla/websocket"
)

func (h *homeworkSpeechClient) capture(item string) {
	h.t.Helper()
	s := h.session
	s.mu.Lock()
	start := s.ring.End / 16
	s.mu.Unlock()
	if err := s.startInput(map[string]any{"item_id": item, "audio_start_ms": json.Number(strconv.FormatInt(start, 10))}); err != nil {
		h.t.Fatal(err)
	}
	s.mu.Lock()
	err := s.ring.Append(make([]byte, 640))
	s.mu.Unlock()
	if err != nil {
		h.t.Fatal(err)
	}
	if err := s.stopInput(map[string]any{"item_id": item}); err != nil {
		h.t.Fatal(err)
	}
}
func (h *homeworkSpeechClient) final(item, text string) {
	h.t.Helper()
	if err := h.session.finishInput(map[string]any{"item_id": item, "transcript": text}); err != nil {
		h.t.Fatal(err)
	}
}
func (h *homeworkSpeechClient) ask(item, text string) {
	h.t.Helper()
	h.capture(item)
	h.final(item, text)
}
func (h *homeworkSpeechClient) nextRequest() (homeworkSpeechRequest, map[string]any) {
	h.t.Helper()
	select {
	case req := <-h.requests:
		content, _ := req.item["content"].([]any)
		if req.settings["enable_search"] != false || len(content) != 1 || req.item["role"] != "user" {
			h.t.Fatal("expected one private text item, search disabled")
		}
		var input map[string]any
		raw, _ := object(content[0])["text"].(string)
		if json.Unmarshal([]byte(raw), &input) != nil {
			h.t.Fatal("invalid private input")
		}
		return req, input
	case <-time.After(3 * time.Second):
		h.t.Fatal("no request to private model")
	}
	return homeworkSpeechRequest{}, nil
}
func (h *homeworkSpeechClient) selector(text string) *websocket.Conn {
	h.t.Helper()
	req, data := h.nextRequest()
	tools, _ := req.settings["tools"].([]any)
	if len(tools) != 1 || object(object(tools[0])["function"])["name"] != "submit_homework_intent" ||
		len(data) != 2 || data["current_request"] != text || data["last_playback"] == nil || strings.Contains(req.settings["instructions"].(string), "private-") {
		h.t.Fatal("classifier received more than the utterance and playback kind, or wrong capabilities")
	}
	return req.upstream
}
func (h *homeworkSpeechClient) decide(ws *websocket.Conn, raw, status string) {
	h.t.Helper()
	call := map[string]any{"type": "function_call", "call_id": "call", "name": "submit_homework_intent", "arguments": raw}
	for _, e := range []map[string]any{
		{"type": "response.created", "response": map[string]string{"id": "route"}},
		{"type": "response.function_call_arguments.done", "response_id": "route", "call_id": "call", "name": call["name"], "arguments": raw},
		{"type": "response.done", "response": map[string]any{"id": "route", "status": status, "output": []any{call}}},
	} {
		if err := ws.WriteJSON(e); err != nil {
			h.t.Fatal(err)
		}
	}
}
func (h *homeworkSpeechClient) classify(text, intent string) {
	h.t.Helper()
	h.decide(h.selector(text), `{"intent":"`+intent+`"}`, "completed")
}
func (h *homeworkSpeechClient) privateReply() (*websocket.Conn, map[string]any) {
	h.t.Helper()
	req, data := h.nextRequest()
	if req.settings["tools"] != nil || object(object(req.settings["audio"])["output"])["voice"] != "test-voice" ||
		strings.Contains(req.settings["instructions"].(string), "private-") {
		h.t.Fatal("private speech enabled a tool, changed voice or included untrusted instructions")
	}
	return req.upstream, data
}
func (h *homeworkSpeechClient) play(ws *websocket.Conn) *liveTurn {
	h.t.Helper()
	sendHomeworkAudio(h.t, ws, 1, true)
	id, n := h.readAudio("end")
	return h.confirmPlayed(id, n)
}

func (h *homeworkSpeechClient) confirmPlayed(id, n int64) *liveTurn {
	h.t.Helper()
	s := h.session
	s.mu.Lock()
	rt := s.output
	if rt == nil || rt.turn.ID != id || rt.turn.User != "" || rt.turn.Generated != "" || rt.asr != nil || rt.homeworkPlayed {
		h.t.Error("private audio entered the ordinary transcript or was assumed played")
	}
	s.mu.Unlock()
	basis := "CoreAudio_dataPlayedBack"
	if h.tablet {
		basis = "wechat_audio_ended"
	}
	if err := s.receiveReceipt(map[string]any{"id": id, "accepted": n, "completed": n, "terminal": "played", "basis": basis}); err != nil {
		h.t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !rt.homeworkPlayed || !rt.turn.PlaybackFinal {
		h.t.Error("lost confirmed private playback")
	}
	return rt
}
func (h *homeworkSpeechClient) noPrivateRecords() {
	h.t.Helper()
	if err := filepath.WalkDir(h.session.directory, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b), "private-") {
			h.t.Errorf("private material entered %s", e.Name())
		}
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
}
func (h *homeworkSpeechClient) observeOrdinary() <-chan string {
	result := make(chan string, 1)
	h.session.generate = func(ctx context.Context, id int64, prompt string, pcm []byte, emit func(string, []byte) error) error {
		result <- prompt
		<-ctx.Done()
		return ctx.Err()
	}
	return result
}
func (h *homeworkSpeechClient) expectOrdinary(wait <-chan string, text string) {
	h.t.Helper()
	select {
	case prompt := <-wait:
		if !strings.Contains(prompt, text) || strings.Contains(prompt, "private-") {
			h.t.Fatal("ordinary prompt missing its request or contains homework")
		}
	case <-time.After(3 * time.Second):
		h.t.Fatal("ordinary speech did not reach the normal route")
	}
}

// Exercise the private speech request, not an inferred model response.
func (h *homeworkSpeechClient) explainQuestion(item, question, previous string) {
	h.t.Helper()
	h.ask(item, question)
	h.classify(question, "explain")
	h.checkExplanation(question, previous)
}

func (h *homeworkSpeechClient) checkExplanation(question, previous string) map[string]any {
	h.t.Helper()
	req, data := h.nextRequest()
	prompt := req.settings["instructions"].(string)
	want := 3
	if previous != "" {
		want++
		if data["previous_question"] != previous || !strings.Contains(prompt, "只用来理解指代") {
			h.t.Fatal("missing or unscoped preceding question")
		}
	}
	if len(data) != want || data["intent"] != "explain" || data["question"] != question || object(data["analysis"])["problem"] != homeworkHint.Problem ||
		strings.Contains(prompt, "private-") || req.settings["tools"] != nil {
		h.t.Fatal("unexpected question context, instructions or tools")
	}
	h.play(req.upstream)
	return object(data["analysis"])
}

func TestHomeworkConsecutiveQuestions(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		t.Run(terminal, func(t *testing.T) {
			h := guidanceClient(t, terminal)
			ordinary := h.observeOrdinary()
			ref := h.submit(homeworkHint)
			h.play(h.speech())
			h.playback(homework.Played)
			const first = "private-为什么要除以四？"
			const second = "private-那这一步怎么验算？"
			const third = "private-能再解释一下吗？"
			h.explainQuestion("one", first, "")
			h.waitStatus(homework.Ready) // A panel refresh keeps the same binding.
			h.explainQuestion("two", second, first)
			h.explainQuestion("three", third, second)
			task, err := h.service().store.Current(h.scope)
			if err != nil || task.Ref != ref || len(task.FollowUps) != 3 || len(h.calls) != 0 {
				t.Fatal("follow-ups must reuse the same analysis")
			}
			h.ask("repeat", "private-再说一次提示")
			h.classify("private-再说一次提示", "repeat")
			h.play(h.speechWithoutClaim())
			h.explainQuestion("four", first, "")
			panel := h.revision("answer", oralSix, homework.OralAnswer)
			revised := homeworkHint
			revised.Answer, revised.Verdict, revised.Hint = "6", "correct", "private-结果正确"
			nextHomeworkCall(t, h.calls, panel["request_id"].(string)).result <- revised
			h.play(h.speech())
			h.playback(homework.Played)
			h.explainQuestion("five", second, "")
			h.ask("ordinary", "我想听故事")
			h.classify("我想听故事", "ordinary")
			h.expectOrdinary(ordinary, "我想听故事")
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkQuestionBoundary(t *testing.T) {
	for _, boundary := range []string{"stop", "progress", "reconnect", "late", "late-between-clauses", "late-after-progress"} {
		t.Run(boundary, func(t *testing.T) {
			h := guidanceClient(t, "mac")
			h.submit(homeworkHint)
			h.play(h.speech())
			h.playback(homework.Played)
			const first = "private-为什么先平均分？"
			const next = "private-那这一步呢？"
			h.ask("one", first)
			h.classify(first, "explain")
			ws, _ := h.privateReply()
			if strings.HasPrefix(boundary, "late") {
				sendHomeworkAudio(t, ws, 1, true)
				id, n := h.readAudio("end")
				if boundary == "late-after-progress" {
					// A full sample count is not a terminal playback receipt.
					if err := h.session.receiveReceipt(map[string]any{"id": id, "accepted": n, "completed": n, "terminal": "progress", "basis": "CoreAudio_dataPlayedBack"}); err != nil {
						t.Fatal(err)
					}
				}
				h.capture("two")
				if err := h.session.receiveReceipt(map[string]any{"id": id, "accepted": n, "completed": n, "terminal": "played", "basis": "CoreAudio_dataPlayedBack"}); err != nil {
					t.Fatal(err)
				}
				if boundary == "late-between-clauses" {
					if err := h.session.previewInput(map[string]any{"item_id": "two", "text": next}); err != nil {
						t.Fatal(err)
					}
					h.capture("tail")
					h.final("two", next)
					h.final("tail", "")
				} else {
					h.final("two", next)
				}
				h.classify(next, "explain")
				h.checkExplanation(next, "")
			} else {
				h.play(ws)
				switch boundary {
				case "stop":
					h.ask("stop", "private-先别讲了")
					h.classify("private-先别讲了", "stop")
					h.statusFrames()
				case "progress":
					h.guidance("progress", "private-检查完了吗", homework.Ready)
				case "reconnect":
					h.disconnect()
					h.connect(true)
					h.session, h.scope = h.app.homeworkSession(h.request("GET", "/homework", ""))
					h.waitStatus(homework.Ready)
				}
				h.explainQuestion("two", next, "")
			}
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkFollowUpIsolated(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	ordinary := h.observeOrdinary()
	ref := h.submit(homeworkHint)
	h.play(h.speech())
	h.playback(homework.Played)
	const question = "private-为什么要这样算"
	h.ask("why", question)
	s := h.session
	s.mu.Lock()
	if len(s.history) != 1 || s.lastInput == nil {
		t.Error("unclassified utterance entered ordinary history")
	}
	s.mu.Unlock()
	h.noPrivateRecords()
	h.classify(question, "explain")
	ws, input := h.privateReply()
	fields := object(input["analysis"])
	if input["question"] != question || fields["problem"] != homeworkHint.Problem || fields["answer"] != homeworkHint.Answer ||
		fields["verdict"] != homeworkHint.Verdict || fields["key_facts"] != homeworkHint.KeyFacts || fields["reason"] != homeworkHint.Reason {
		t.Fatal("explanation failed to reuse the current analysis")
	}
	h.play(ws)
	h.ask("repeat", "private-再说一次提示")
	h.classify("private-再说一次提示", "repeat")
	h.play(h.speechWithoutClaim())
	task, err := h.app.homework.store.Current(h.scope)
	if err != nil || task.Ref != ref || task.Playback != homework.Played || len(task.FollowUps) != 2 || task.FollowUps[0] != question || task.FollowUps[1] != "private-再说一次提示" {
		t.Fatal("missing same-version follow-ups or changed initial evidence")
	}
	h.ask("ordinary", "我想听故事")
	h.classify("我想听故事", "ordinary")
	h.expectOrdinary(ordinary, "我想听故事")
	h.disconnect()
	h.noPrivateRecords()
}
func (h *homeworkSpeechClient) speechWithoutClaim() *websocket.Conn {
	h.t.Helper()
	ws, input := h.privateReply()
	if len(input) != 2 || input["hint"] != homeworkHint.Hint || input["verdict"] != homeworkHint.Verdict {
		h.t.Fatal("repeat exposed more than the initial hint")
	}
	return ws
}

func (h *homeworkSpeechClient) waitInputRetired() {
	h.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		h.session.mu.Lock()
		retired := h.session.lastInput == nil
		h.session.mu.Unlock()
		if retired {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatal("private classification stranded the capture")
		}
		runtime.Gosched()
	}
}

func TestHomeworkFollowUpPending(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	h.do(h.request("POST", "/homework", ""), 200)
	call := nextHomeworkCall(t, h.calls, hwFirst)
	for _, intent := range []string{"progress", "explain", "repeat", "resubmit"} {
		h.ask(intent, "private-问题")
		h.classify("private-问题", intent)
		ws, data := h.privateReply()
		if data["intent"] != intent || (intent == "resubmit" && len(data) != 1) || (intent != "resubmit" && (len(data) != 2 || data["status"] != "pending")) {
			t.Fatal("pending analysis leaked a guess or pretended to recheck")
		}
		h.play(ws)
		if call.ctx.Err() != nil {
			t.Fatal("follow-up canceled the running analysis")
		}
		if intent == "resubmit" && h.session.homeworkTopic.Load().announcement.Err() == nil {
			t.Fatal("resubmission did not silence the obsolete first hint")
		}
	}
	call.result <- homeworkHint
	h.waitStatus("ready")
	if task, err := h.app.homework.store.Current(h.scope); err != nil || task.Ref != call.ref || len(task.FollowUps) != 4 {
		t.Fatal("new analysis or missing private associations")
	}
	h.ask("resubmit-again", "private-我改好了")
	h.classify("private-我改好了", "resubmit")
	ws, data := h.privateReply()
	if data["intent"] != "resubmit" || len(data) != 1 {
		t.Fatal("resubmission reused an obsolete analysis")
	}
	h.play(ws)
	h.disconnect()
	h.noPrivateRecords()
}

func TestHomeworkFollowUpOrdinaryKeepsAnalysis(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	ordinary := h.observeOrdinary()
	h.do(h.request("POST", "/homework", ""), 200)
	call := nextHomeworkCall(t, h.calls, hwFirst)
	h.ask("ordinary", "二加三是多少")
	h.classify("二加三是多少", "ordinary")
	h.expectOrdinary(ordinary, "二加三是多少")
	if call.ctx.Err() != nil {
		t.Fatal("ordinary interruption canceled analysis")
	}
	call.result <- homeworkHint
	h.waitStatus("ready")
	if task, err := h.app.homework.store.Current(h.scope); err != nil || task.Ref != call.ref || len(task.FollowUps) != 0 || task.Playback != "waiting" {
		t.Fatal("ordinary question claimed or edited the homework")
	}
	if err := h.session.interrupt(); err != nil {
		t.Fatal(err)
	}
	h.play(h.speech())
	h.playback(homework.Played)
}

func TestHomeworkFollowUpTakeover(t *testing.T) {
	for _, intent := range []string{"stop", "explain", "repeat"} {
		t.Run(intent, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ref := h.submit(homeworkHint)
			_ = h.speech() // Upstream has not yet supplied its first packet.
			h.ask("direct", "private-话轮")
			req, data := h.nextRequest()
			if data["last_playback"] != "none" {
				t.Fatal("claimed hint counted as playback")
			}
			h.decide(req.upstream, `{"intent":"`+intent+`"}`, "completed")
			if intent == "stop" {
				h.waitInputRetired()
				h.session.mu.Lock()
				idle := h.session.homeworkIdleLocked() && len(h.session.history) == 0
				h.session.mu.Unlock()
				if !idle {
					t.Fatal("stopping explanation created another answer")
				}
				h.waitStatus("ready")
				h.ask("again", "private-再说一次提示")
				h.classify("private-再说一次提示", "repeat")
				h.play(h.speechWithoutClaim())
			} else if intent == "repeat" {
				h.play(h.speechWithoutClaim())
			} else {
				ws, input := h.privateReply()
				if object(input["analysis"])["problem"] != homeworkHint.Problem {
					t.Fatal("direct explanation lost its question")
				}
				h.play(ws)
			}
			task := h.playback(homework.Unknown)
			if task.Ref != ref || task.Status != homework.Ready || task.Analysis != homeworkHint || len(task.FollowUps) != 1 {
				t.Fatal("direct speech retired the analysis or changed initial delivery")
			}
			if h.session.homeworkTopic.Load().announcement.Err() == nil {
				t.Fatal("silent first hint still eligible after direct request")
			}
		})
	}
}

func TestHomeworkFollowUpCancel(t *testing.T) {
	for _, intent := range []string{"cancel", "switch"} {
		t.Run(intent, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			h.do(h.request("POST", "/homework", ""), 200)
			call := nextHomeworkCall(t, h.calls, hwFirst)
			h.ask("cancel", "private-不用查了")
			h.classify("private-不用查了", intent)
			for {
				var frame map[string]any
				if err := h.ws.ReadJSON(&frame); err != nil {
					t.Fatal(err)
				}
				if frame["type"] != "status" || frame["session_id"] != h.sessionID || len(frame) != 3 {
					t.Fatal("cancellation must emit an empty scoped status")
				}
				if frame["code"] == "homework_changed" {
					break
				}
				if frame["code"] != "listening" && frame["code"] != "thinking" {
					t.Fatal("missing panel notification")
				}
			}
			task, err := h.app.homework.store.Current(h.scope)
			if err != nil || task.Ref != call.ref || task.Status != homework.Canceled || call.ctx.Err() == nil {
				t.Fatal("panel signaled before cancellation was durable")
			}
			call.result <- homeworkHint
			ws, input := h.privateReply()
			if len(input) != 1 || input["intent"] != intent {
				t.Fatal("cancellation acknowledgement leaked private material")
			}
			h.play(ws)
			h.waitStatus("canceled")
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkFollowUpNoGuess(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	answer := homework.Analysis{Verdict: "insufficient", Reason: "private-blur", Clarification: "请补拍■处的组数。"}
	h.submit(answer)
	h.play(h.expectSpeech("请补拍黑色方块处的组数。"))
	h.playback(homework.Played)
	h.ask("why", "private-解释一下")
	h.classify("private-解释一下", "explain")
	ws, input := h.privateReply()
	if len(input) != 2 || input["verdict"] != "insufficient" || input["clarification"] != "请补拍黑色方块处的组数。" {
		t.Fatal("blurred question was explained instead of clarified")
	}
	h.play(ws)
	for _, tc := range []struct{ name, args, status string }{
		{"duplicate", `{"intent":"cancel","intent":"ordinary"}`, "completed"},
		{"extra", `{"intent":"ordinary","extra":"value"}`, "completed"},
		{"unknown", `{"intent":"answer"}`, "completed"},
		{"incomplete", `{"intent":"cancel"}`, "incomplete"},
		{"ambiguous", `{"intent":"clarify"}`, "completed"},
	} {
		h.ask(tc.name, "private-这里呢")
		h.decide(h.selector("private-这里呢"), tc.args, tc.status)
		ws, data := h.privateReply()
		if len(data) != 1 || data["intent"] != "clarify" {
			t.Fatalf("unsafe fallback for %s", tc.name)
		}
		h.play(ws)
	}
	if task, err := h.app.homework.store.Current(h.scope); err != nil || task.Status != homework.Retake || len(task.FollowUps) != 1 {
		t.Fatal("invalid intent mutated the task")
	}
	h.disconnect()
	h.noPrivateRecords()
}

func TestHomeworkFollowUpReconnected(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	h.do(h.request("POST", "/homework", ""), 200)
	call := nextHomeworkCall(t, h.calls, hwFirst)
	h.disconnect()
	h.connect(true)
	h.session, h.scope = h.app.homeworkSession(h.request("GET", "/homework", ""))
	if h.session == nil || h.session.homeworkTopic.Load() != nil {
		t.Fatal("new connection inherited old panel")
	}
	call.result <- homeworkHint
	h.waitStatus("ready")
	h.ask("again", "private-这一步为什么")
	h.classify("private-这一步为什么", "explain")
	ws, input := h.privateReply()
	if object(input["analysis"])["problem"] != homeworkHint.Problem {
		t.Fatal("reconnect did not reuse saved analysis")
	}
	h.play(ws)
	if task, err := h.app.homework.store.Current(h.scope); err != nil || task.Ref != call.ref || task.Playback != "waiting" || len(task.FollowUps) != 1 {
		t.Fatal("reconnect claimed the old automatic delivery")
	}
	h.disconnect()
	h.noPrivateRecords()
}

func TestHomeworkFollowUpStaleCapture(t *testing.T) {
	for _, stage := range []string{"capture", "classification", "revoke", "newer-input"} {
		t.Run(stage, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ref := h.submit(homeworkHint)
			h.play(h.speech())
			h.playback(homework.Played)
			h.capture("old")
			var selector *websocket.Conn
			if stage != "capture" {
				h.final("old", "private-这一步")
				selector = h.selector("private-这一步")
			}
			switch stage {
			case "revoke":
				h.app.mu.Lock()
				h.app.leases[h.id].revoked = true
				h.app.mu.Unlock()
				h.decide(selector, `{"intent":"cancel"}`, "completed")
			case "newer-input":
				h.ask("new", "private-现在呢")
				h.classify("private-现在呢", "progress")
				ws, data := h.privateReply()
				if data["status"] != "ready" {
					t.Fatal("newer question lost its topic")
				}
				h.play(ws)
			default:
				req := h.request("POST", "/homework", homeworkRef(ref))
				req.Header.Set("X-Homework-Request", hwSecond)
				h.do(req, 200)
				next := nextHomeworkCall(t, h.calls, hwSecond)
				if stage == "capture" {
					h.final("old", "private-这一步")
				}
				h.waitInputRetired()
				h.session.mu.Lock()
				if len(h.session.history) != 1 {
					t.Error("stale input became an ordinary turn")
				}
				h.session.mu.Unlock()
				next.result <- homeworkHint
				h.play(h.speech())
				h.playback(homework.Played)
				ref = next.ref
			}
			h.waitInputRetired()
			h.disconnect()
			task, err := h.app.homework.store.Current(h.scope)
			want := 0
			if stage == "newer-input" {
				want = 1
			}
			if err != nil || task.Ref != ref || task.Status != homework.Ready || len(task.FollowUps) != want {
				t.Fatal("stale input changed current task")
			}
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkFollowUpWithdrawal(t *testing.T) {
	for _, action := range []string{"clear", "cancel", "replace"} {
		t.Run(action, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ref := homeworkRef(h.submit(homeworkHint))
			h.play(h.speech())
			h.playback(homework.Played)
			h.ask("direct", "private-这里怎么算")
			h.classify("private-这里怎么算", "explain")
			ws, _ := h.privateReply()
			sendHomeworkAudio(t, ws, 1, true)
			id, n := h.readAudio("end")
			s := h.session
			s.mu.Lock()
			rt := s.output
			s.mu.Unlock()
			switch action {
			case "clear":
				h.do(h.request("DELETE", "/homework", ref), 200)
			case "cancel":
				h.do(h.request("POST", "/homework/cancel", ref), 200)
			case "replace":
				req := h.request("POST", "/homework", ref)
				req.Header.Set("X-Homework-Request", hwSecond)
				h.do(req, 200)
			}
			if rt.homeworkAllowed() {
				t.Fatal("withdrawal left the old private answer eligible")
			}
			var drain map[string]any
			if err := h.ws.ReadJSON(&drain); err != nil || drain["type"] != "drain" || drain["id"] != float64(id) || drain["sent"] != float64(n) {
				t.Fatal("withdrawal did not drain the pending player")
			}
			h.receipt(id, n, n, "drained")
			select {
			case <-rt.turn.DrainDone:
			case <-time.After(3 * time.Second):
				t.Fatal("drain did not finish")
			}
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkFollowUpCarry(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(strconv.FormatBool(replace), func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ref := h.submit(homeworkHint)
			h.play(h.speech())
			h.playback(homework.Played)
			h.capture("a")
			if err := h.session.previewInput(map[string]any{"item_id": "a", "text": "private-前半句"}); err != nil {
				t.Fatal(err)
			}
			if replace {
				req := h.request("POST", "/homework", homeworkRef(ref))
				req.Header.Set("X-Homework-Request", hwSecond)
				h.do(req, 200)
				_ = nextHomeworkCall(t, h.calls, hwSecond)
			}
			h.capture("b")
			h.final("a", "private-前半句")
			h.noPrivateRecords()
			h.final("b", "后半句")
			want := "private-前半句，后半句"
			if replace {
				want = "后半句"
			}
			h.classify(want, "progress")
			ws, _ := h.privateReply()
			h.play(ws)
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkFollowUpPlaybackAtCapture(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	h.submit(homeworkHint)
	sendHomeworkAudio(t, h.speech(), 1, true)
	id, n := h.readAudio("end")
	s := h.session
	h.capture("a")
	// Completion arrived after the utterance, before its final transcript.
	if err := s.receiveReceipt(map[string]any{"id": id, "accepted": n, "completed": n, "terminal": "played", "basis": "CoreAudio_dataPlayedBack"}); err != nil {
		t.Fatal(err)
	}
	h.playback(homework.Played)
	h.final("a", "private-继续")
	req, data := h.nextRequest()
	if data["last_playback"] != "none" {
		t.Fatal("late receipt changed the context of an earlier utterance")
	}
	h.decide(req.upstream, `{"intent":"repeat"}`, "completed")
	rt := h.play(h.speechWithoutClaim())
	<-rt.done
	if rt.ctx.Err() != nil {
		t.Fatal("natural completion of a direct answer canceled generation")
	}
	h.ask("b", "private-继续")
	req, data = h.nextRequest()
	if data["last_playback"] != "homework" {
		t.Fatal("ignored real playback")
	}
	h.decide(req.upstream, `{"intent":"progress"}`, "completed")
	ws, _ := h.privateReply()
	h.play(ws)
}

// A receipt can arrive between the opening words and a pause. Classification
// and the preceding question must both follow the words that actually survive.
func TestHomeworkSplitPlaybackAtCapture(t *testing.T) {
	const first = "private-那这一步"
	const prior = "private-为什么要除以四？"
	for _, terminal := range []string{"mac", "tablet"} {
		for _, source := range []string{"revision", "explanation"} {
			for _, split := range []string{"already-played", "joined", "breath", "three", "restart", "middle-restart", "preview-only"} {
				t.Run(terminal+"/"+source+"/"+split, func(t *testing.T) {
					h := guidanceClient(t, terminal)
					ref := h.submit(homeworkHint)
					h.play(h.speech())
					h.playback(homework.Played)
					var ws *websocket.Conn
					if source == "revision" {
						panel := h.revision("answer", oralSix, homework.OralAnswer)
						call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
						ref = call.ref
						revised := homeworkHint
						revised.Answer, revised.Verdict, revised.Hint = "6", "correct", "private-结果正确"
						call.result <- revised
						ws = h.speech()
					} else {
						h.ask("why", prior)
						h.classify(prior, "explain")
						ws, _ = h.privateReply()
					}
					sendHomeworkAudio(t, ws, 1, true)
					id, n := h.readAudio("end")
					if split == "already-played" {
						h.confirmPlayed(id, n)
						h.capture("first")
					} else {
						h.capture("first")
						h.confirmPlayed(id, n)
					}
					if err := h.session.previewInput(map[string]any{"item_id": "first", "text": first}); err != nil {
						t.Fatal(err)
					}
					tail, want := "怎么验算？", first+"，怎么验算？"
					switch split {
					case "breath":
						tail, want = "", first
					case "preview-only":
						tail, want = "private-能再讲一下吗？", "private-能再讲一下吗？"
					case "restart", "middle-restart":
						tail, want = first+"怎么验算？", first+"怎么验算？"
					}
					h.capture("tail")
					if split != "preview-only" {
						h.final("first", first)
					}
					third := split == "three" || split == "middle-restart"
					if third {
						if err := h.session.previewInput(map[string]any{"item_id": "tail", "text": tail}); err != nil {
							t.Fatal(err)
						}
						h.capture("end")
					}
					h.final("tail", tail)
					if third {
						h.final("end", "")
					}
					last, previous := "homework", ""
					startedBeforeReceipt := split == "joined" || split == "breath" || split == "three"
					if source == "revision" && startedBeforeReceipt {
						last = "none" // The older hint belongs to another version.
					}
					if source == "explanation" && !startedBeforeReceipt {
						previous = prior
					}
					req, data := h.nextRequest()
					if len(data) != 2 || data["current_request"] != want || data["last_playback"] != last {
						t.Fatalf("wrong capture context: got playback %v, want %s, text matches %t", data["last_playback"], last, data["current_request"] == want)
					}
					h.decide(req.upstream, `{"intent":"explain"}`, "completed")
					analysis := h.checkExplanation(want, previous)
					if source == "revision" && (analysis["answer"] != "6" || analysis["verdict"] != "correct") {
						t.Fatal("follow-up explained the old answer")
					}
					task, err := h.service().store.Current(h.scope)
					if err != nil || task.Ref != ref || len(h.calls) != 0 {
						t.Fatal("follow-up changed the checked answer")
					}
					h.disconnect()
					h.noPrivateRecords()
				})
			}
		}
	}
}

func TestHomeworkFollowUpFailedCancel(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	ref := h.submit(homeworkHint)
	h.play(h.speech())
	h.playback(homework.Played)
	h.ask("old", "private-取消检查")
	ws := h.selector("private-取消检查")
	// Simulate the store losing the current photo before the tool terminal.
	paths, err := filepath.Glob(filepath.Join(h.app.root, ".homework", "*-"+ref.Token+".jpg"))
	if err != nil || len(paths) != 1 {
		t.Fatal("expected one synthetic photo")
	}
	if err := os.Remove(paths[0]); err != nil {
		t.Fatal(err)
	}
	h.decide(ws, `{"intent":"cancel"}`, "completed")
	if codes := strings.Join(h.statusFrames(), ","); codes != "listening,thinking,homework_changed,turn_failed" {
		t.Fatalf("wrong notification for failed cancellation: %s", codes)
	}
	h.disconnect()
	h.noPrivateRecords()
}

// A barrier orders all status frames emitted for an already retired input.
func (h *homeworkSpeechClient) statusFrames() []string {
	h.t.Helper()
	h.waitInputRetired()
	return h.statusBarrier()
}

// The caller may deliberately keep the classification response outstanding.
func (h *homeworkSpeechClient) statusBarrier() []string {
	h.t.Helper()
	if err := h.session.send(map[string]any{"type": "status", "code": "test_barrier"}); err != nil {
		h.t.Fatal(err)
	}
	var codes []string
	for {
		var event map[string]any
		if err := h.ws.ReadJSON(&event); err != nil {
			h.t.Fatal(err)
		}
		if event["code"] == "test_barrier" {
			return codes
		}
		if event["type"] != "status" || event["session_id"] != h.sessionID {
			h.t.Fatal("unexpected output instead of status")
		}
		codes = append(codes, event["code"].(string))
	}
}

func TestHomeworkRejectedInputStatus(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		for _, cause := range []string{"empty", "low-energy", "during-playback", "late-final", "revoked"} {
			t.Run(terminal+"/"+cause, func(t *testing.T) {
				h := guidanceClient(t, terminal)
				s := h.session
				ref := h.submit(homeworkHint)
				sendHomeworkAudio(t, h.speech(), 1, true)
				id, n := h.readAudio("end")
				if cause != "during-playback" && cause != "late-final" {
					h.confirmPlayed(id, n)
					h.playback(homework.Played)
				}
				h.capture("noise")
				if cause == "late-final" {
					h.confirmPlayed(id, n)
					h.playback(homework.Played)
				}
				text := ""
				if cause == "low-energy" {
					s.mu.Lock()
					s.cfg.Speaker = &speakerlive.Config{}
					s.speakerFailed = true
					s.lastInput.speakerReason = "low_energy"
					s.mu.Unlock()
					text = "private-微弱声音"
				}
				if cause == "revoked" {
					h.app.mu.Lock()
					h.app.leases[h.id].revoked = true
					h.app.mu.Unlock()
				}
				h.final("noise", text)
				want := "listening,homework_idle"
				switch cause {
				case "during-playback", "late-final":
					want = ""
				case "revoked":
					want = "listening"
				}
				if got := strings.Join(h.statusFrames(), ","); got != want {
					t.Fatalf("rejected input status %q, want %q", got, want)
				}
				if cause == "during-playback" {
					h.confirmPlayed(id, n)
					h.playback(homework.Played)
				}
				task, err := h.service().store.Current(h.scope)
				if err != nil || task.Ref != ref || len(task.FollowUps) != 0 || len(h.calls) != 0 || len(h.requests) != 0 {
					t.Fatal("noise changed the task or triggered another model request")
				}
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

func TestHomeworkNoiseWhileClassifying(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		for _, action := range []string{"resume", "clear"} {
			t.Run(terminal+"/"+action, func(t *testing.T) {
				h := guidanceClient(t, terminal)
				ref := h.submit(homeworkHint)
				h.play(h.speech())
				h.playback(homework.Played)
				h.ask("valid", "private-再说一遍")
				ws := h.selector("private-再说一遍")
				if got := h.statusBarrier(); len(got) == 0 || got[len(got)-1] != "thinking" {
					t.Fatalf("expected classification: %v", got)
				}
				h.capture("noise")
				want := ""
				if action == "clear" {
					h.do(h.request("DELETE", "/homework", homeworkRef(ref)), 200)
					want = "homework_idle"
				}
				h.final("noise", "")
				if got := strings.Join(h.statusBarrier(), ","); got != want {
					t.Fatalf("noise during classification sent %q, want %q", got, want)
				}
				if action == "resume" {
					h.decide(ws, `{"intent":"repeat"}`, "completed")
					h.play(h.speechWithoutClaim())
				} else {
					h.waitInputRetired()
					h.waitStatus("empty")
				}
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

func TestHomeworkWithdrawalBeforePlayback(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		for _, action := range []string{"clear", "preview", "failure", "revoked", "withdraw"} {
			t.Run(terminal+"/"+action, func(t *testing.T) {
				h := guidanceClient(t, terminal)
				ref := h.submit(homeworkHint)
				h.play(h.speech())
				h.playback(homework.Played)
				h.ask("repeat", "private-再说一遍提示")
				h.classify("private-再说一遍提示", "repeat")
				_ = h.speechWithoutClaim() // Leave the first audio packet outstanding.
				if got := h.statusFrames(); len(got) == 0 || got[len(got)-1] != "thinking" {
					t.Fatalf("expected a pending reply: %v", got)
				}
				s := h.session
				s.mu.Lock()
				rt := s.output
				s.mu.Unlock()
				capturing := action != "revoked" && action != "withdraw"
				if capturing {
					h.capture("empty")
				}
				want := "homework_idle"
				switch action {
				case "revoked", "withdraw":
					if action == "revoked" {
						h.app.mu.Lock()
						h.app.leases[h.id].revoked = true
						h.app.mu.Unlock()
						want = ""
					}
					if err := s.interruptFrom(rt, "homework_withdrawn"); err != nil {
						t.Fatal(err)
					}
				case "clear":
					h.do(h.request("DELETE", "/homework", homeworkRef(ref)), 200)
				case "preview":
					if err := s.previewInput(map[string]any{"item_id": "empty", "text": "先别讲了"}); err != nil {
						t.Fatal(err)
					}
				case "failure":
					if err := s.interruptExpected(rt); err != nil {
						t.Fatal(err)
					}
					want = "turn_failed"
				}
				select {
				case <-rt.ctx.Done():
				case <-time.After(3 * time.Second):
					t.Fatal("reply was not withdrawn")
				}
				if capturing {
					h.final("empty", "")
				}
				if got := strings.Join(h.statusFrames(), ","); got != want {
					t.Fatalf("withdrawal before playback left status %q, want %q", got, want)
				}
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

func TestHomeworkRejectedInputDuringDrain(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		t.Run(terminal, func(t *testing.T) {
			h := guidanceClient(t, terminal)
			h.submit(homeworkHint)
			sendHomeworkAudio(t, h.speech(), 1, false)
			id, n := h.readAudio("packet")
			h.ask("stop", "private-先不要讲")
			h.classify("private-先不要讲", "stop")
			var drain map[string]any
			if err := h.ws.ReadJSON(&drain); err != nil || drain["type"] != "drain" || drain["id"] != float64(id) {
				t.Fatal("interrupted hint did not drain")
			}
			h.statusFrames()
			h.ask("noise", "")
			if codes := h.statusFrames(); len(codes) != 0 {
				t.Fatalf("noise took the call note away from draining audio: %v", codes)
			}
			basis := "CoreAudio_dataPlayedBack"
			if h.tablet {
				basis = "wechat_audio_ended"
			}
			if err := h.session.receiveReceipt(map[string]any{"id": id, "accepted": n, "completed": n, "terminal": "drained", "basis": basis}); err != nil {
				t.Fatal(err)
			}
			h.playback(homework.Unknown)
			h.ask("next", "private-再说一次提示")
			h.classify("private-再说一次提示", "repeat")
			h.play(h.speechWithoutClaim())
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkFollowUpQuietStop(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	h.submit(homeworkHint)
	h.play(h.speech())
	h.playback(homework.Played)
	h.ask("quiet", "private-先不要讲")
	h.classify("private-先不要讲", "stop")
	if codes := strings.Join(h.statusFrames(), ","); codes != "listening,thinking,homework_idle" {
		t.Fatalf("silent stop left the Mac busy: %s", codes)
	}
}

func TestHomeworkFollowUpMissingBeforeClassification(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	ref := h.submit(homeworkHint)
	h.play(h.speech())
	h.playback(homework.Played)
	h.capture("stale")
	// The store's own retention sweep can remove a question without HTTP.
	if err := h.app.homework.store.ClearCurrent(h.scope, ref); err != nil {
		t.Fatal(err)
	}
	h.final("stale", "private-这个要怎么算")
	deadline := time.Now().Add(3 * time.Second)
	for {
		h.session.mu.Lock()
		retired := h.session.lastInput == nil
		h.session.mu.Unlock()
		if len(h.requests) != 0 {
			t.Fatal("sent an utterance after the task disappeared")
		}
		if retired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expired capture did not retire")
		}
		runtime.Gosched()
	}
	codes := h.statusFrames()
	if topic := h.session.homeworkTopic.Load(); topic == nil || topic.ref != (homework.Ref{}) || !strings.HasSuffix(strings.Join(codes, ","), "homework_changed,homework_idle") {
		t.Fatal("expired topic kept capturing later turns")
	}
	h.ask("new", oralSix)
	h.classify(oralSix, "select_photo")
	ws, data := h.privateReply()
	if data["intent"] != "select_photo" || len(h.calls) != 0 {
		t.Fatal("expired question allowed a new check")
	}
	h.play(ws)
	h.disconnect()
	h.noPrivateRecords()
}

func TestHomeworkFollowUpStopDuringDrain(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	h.submit(homeworkHint)
	sendHomeworkAudio(t, h.speech(), 1, false)
	id, n := h.readAudio("packet")
	h.ask("stop", "private-先不要再讲下去了")
	h.classify("private-先不要再讲下去了", "stop")
	var drain map[string]any
	if err := h.ws.ReadJSON(&drain); err != nil || drain["type"] != "drain" || drain["id"] != float64(id) {
		t.Fatal("expected interrupted homework to drain")
	}
	for _, code := range h.statusFrames() {
		if code == "homework_idle" {
			t.Fatal("silent stop replaced the pending drain indication")
		}
	}
	h.receipt(id, n, n, "drained")
	h.playback(homework.Unknown)
}

func TestHomeworkFollowUpEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, route   string
		panel, submit bool
	}{
		{"empty", "C", true, false}, {"legacy", "C", false, true}, {"other-route", "B", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, tc.route, tc.panel)
			ordinary := h.observeOrdinary()
			if tc.submit {
				h.submit(homeworkHint)
			}
			if topic := h.session.homeworkTopic.Load(); topic.hasPhoto() || (tc.name != "empty" && topic != nil) {
				t.Fatal("ineligible session attached private topic")
			}
			h.ask("normal", "我想听故事")
			if tc.name == "empty" {
				h.classify("我想听故事", "ordinary")
			}
			h.expectOrdinary(ordinary, "我想听故事")
		})
	}
}

func (h *homeworkSpeechClient) losePanelPhoto(ref homework.Ref, loss string) {
	t := h.t
	t.Helper()
	if loss == "expired" {
		if err := h.service().store.ClearCurrent(h.scope, ref); err != nil {
			t.Fatal(err)
		}
	} else {
		dir := ".homework"
		if h.tablet {
			dir = ".homework-tablet"
		}
		paths, err := filepath.Glob(filepath.Join(h.app.root, dir, "*-"+ref.Token+".jpg"))
		if err != nil || len(paths) != 1 {
			t.Fatal("expected one synthetic photo")
		}
		if err := os.Remove(paths[0]); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHomeworkPanelWithdrawalDuringWrite(t *testing.T) {
	for _, intent := range []string{"cancel", homework.Recalculate, homework.OralAnswer} {
		for _, loss := range []string{"expired", "missing"} {
			t.Run(intent+"/"+loss, func(t *testing.T) {
				h := newHomeworkSpeechClient(t, "C", true)
				ref := h.submit(homeworkHint)
				h.play(h.speech())
				h.playback(homework.Played)
				service := h.service()
				base, err := service.store.Current(h.scope)
				if err != nil {
					t.Fatal(err)
				}
				// Keep the authorization hook off the network session. Its second
				// check runs after reading the snapshot, just before the write.
				s := &Session{ctx: t.Context(), homeworkReady: make(chan homeworkJob, 1)}
				s.homeworkPanel.Store(true)
				service.mu.Lock()
				s.bindHomework(service, h.scope, base)
				service.mu.Unlock()
				topic := s.homeworkTopic.Load()
				checks := 0
				s.homeworkActive = func() bool {
					checks++
					if checks == 2 {
						h.losePanelPhoto(ref, loss)
					}
					return true
				}
				reply, err := s.resolveHomework(t.Context(), &pendingInput{homework: topic}, intent, "private-再查")
				if err == nil {
					t.Fatal("lost failed mutation error")
				}
				if reply == nil || !reply.changed || !reply.silent || reply.topic == nil ||
					reply.topic != s.homeworkTopic.Load() || reply.topic.hasPhoto() ||
					topic.ctx.Err() == nil || topic.announcement.Err() == nil || len(h.requests) != 0 || len(h.calls) != 0 {
					t.Fatal("failed mutation left stale panel or speech")
				}
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

func TestHomeworkPanelWithdrawal(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		for _, loss := range []string{"expired", "missing"} {
			t.Run(terminal+"/"+loss, func(t *testing.T) {
				h := guidanceClient(t, terminal)
				ref := h.submit(homeworkHint)
				h.play(h.speech())
				h.playback(homework.Played)
				if h.waitStatus("ready")["hint"] == nil {
					t.Fatal("expected a visible hint before withdrawal")
				}
				h.ask("follow", "private-这一步")
				ws := h.selector("private-这一步")
				h.losePanelPhoto(ref, loss)
				h.decide(ws, `{"intent":"explain"}`, "completed")
				codes := strings.Join(h.statusFrames(), ",")
				if strings.Count(codes, "homework_changed") != 1 {
					t.Fatalf("stale panel did not receive exactly one refresh: %s", codes)
				}
				panel := h.do(h.request("GET", "/homework", ""), 200)
				if loss == "expired" && (panel["status"] != "empty" || len(panel) != 1) {
					t.Fatal("expired task not cleared from the panel")
				}
				if loss == "missing" && (panel["status"] != "failed" || panel["ref"] != homeworkRef(ref)) {
					t.Fatal("missing image did not retain the recovery reference")
				}
				if panel["hint"] != nil || panel["photo_id"] != nil || panel["verdict"] != nil ||
					h.session.homeworkTopic.Load().hasPhoto() || len(h.calls) != 0 || len(h.requests) != 0 {
					t.Fatal("refresh leaked the old result or started new work")
				}
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

func TestHomeworkFollowUpLostPhoto(t *testing.T) {
	for _, action := range []string{"clear", "replace"} {
		t.Run(action, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ordinary := h.observeOrdinary()
			ref := h.submit(homeworkHint)
			h.play(h.speech())
			h.playback(homework.Played)
			paths, err := filepath.Glob(filepath.Join(h.app.root, ".homework", "*-"+ref.Token+".jpg"))
			if err != nil || len(paths) != 1 {
				t.Fatal("expected one synthetic photo")
			}
			if err := os.Remove(paths[0]); err != nil {
				t.Fatal(err)
			}
			h.ask("lost", "private-这道题")
			if codes := strings.Join(h.statusFrames(), ","); codes != "listening,thinking,homework_changed,turn_failed" || h.session.homeworkTopic.Load().hasPhoto() {
				t.Fatalf("lost photo still owns speech: %s", codes)
			}
			for range 2 {
				if task := h.waitStatus("failed"); task["ref"] != homeworkRef(ref) || h.session.homeworkTopic.Load().hasPhoto() {
					t.Fatal("recovery-only panel query reactivated speech")
				}
			}
			h.ask("chat", "讲个故事")
			h.classify("讲个故事", "ordinary")
			h.expectOrdinary(ordinary, "讲个故事")
			if action == "clear" {
				h.do(h.request("DELETE", "/homework", homeworkRef(ref)), 200)
				h.waitStatus("empty")
			} else {
				req := h.request("POST", "/homework", homeworkRef(ref))
				req.Header.Set("X-Homework-Request", hwSecond)
				h.do(req, 200)
				next := nextHomeworkCall(t, h.calls, hwSecond)
				if topic := h.session.homeworkTopic.Load(); topic == nil || topic.ref != next.ref {
					t.Fatal("new photo did not restore the topic")
				}
				next.result <- homeworkHint
				h.waitStatus("ready")
			}
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkFollowUpUnconfirmedInput(t *testing.T) {
	for _, tc := range []struct{ intent, text, noise string }{
		{"ordinary", "讲个故事", ""},
		{"cancel", "private-取消检查", "旁人说话"},
	} {
		t.Run(tc.intent, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ordinary := h.observeOrdinary()
			h.submit(homeworkHint)
			first := h.play(h.speech())
			<-first.done
			h.playback(homework.Played)
			s := h.session
			if tc.noise != "" {
				s.cfg.Speaker = &speakerlive.Config{}
				s.speakerFailed = true
			}
			h.ask("valid", tc.text)
			ws := h.selector(tc.text)
			s.mu.Lock()
			original := s.lastInput
			s.mu.Unlock()
			h.capture("noise")
			if tc.noise != "" {
				s.mu.Lock()
				s.lastInput.speakerReason = "low_energy"
				s.mu.Unlock()
			}
			h.final("noise", tc.noise)
			s.mu.Lock()
			restored := s.lastInput == original && !original.retired && len(original.pcm) > 0
			s.mu.Unlock()
			if !restored {
				t.Fatal("rejected capture erased a confirmed utterance awaiting classification")
			}
			h.decide(ws, `{"intent":"`+tc.intent+`"}`, "completed")
			if tc.intent == "ordinary" {
				h.expectOrdinary(ordinary, tc.text)
			} else {
				ack, data := h.privateReply()
				if data["intent"] != "cancel" || h.waitStatus("canceled")["status"] != "canceled" {
					t.Fatal("noise defeated an explicit cancellation")
				}
				if codes := strings.Join(h.statusFrames(), ","); !strings.Contains(codes, "homework_changed") || strings.Contains(codes, "homework_idle") {
					t.Fatalf("noise lost the cancellation or signaled idle during it: %s", codes)
				}
				h.play(ack)
			}
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkFollowUpLostDuringClassification(t *testing.T) {
	for _, action := range []string{"missing", "expired", "ordinary", "expired-cancel"} {
		t.Run(action, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ordinary := h.observeOrdinary()
			ref := h.submit(homeworkHint)
			_ = h.speech() // Claimed but not yet begun.
			old := h.session.homeworkTopic.Load()
			h.ask("old", "private-这一步")
			ws := h.selector("private-这一步")
			if action == "missing" {
				paths, err := filepath.Glob(filepath.Join(h.app.root, ".homework", "*-"+ref.Token+".jpg"))
				if err != nil || len(paths) != 1 {
					t.Fatal("expected one synthetic photo")
				}
				if err := os.Remove(paths[0]); err != nil {
					t.Fatal(err)
				}
			} else if err := h.app.homework.store.ClearCurrent(h.scope, ref); err != nil {
				t.Fatal(err)
			}
			intent := "explain"
			if action == "ordinary" {
				intent = "ordinary"
			} else if action == "expired-cancel" {
				intent = "cancel"
			}
			h.decide(ws, `{"intent":"`+intent+`"}`, "completed")
			codes := strings.Join(h.statusFrames(), ",")
			if strings.Count(codes, "homework_changed") != 1 ||
				(action == "expired-cancel" && !strings.HasSuffix(codes, "turn_failed")) {
				t.Fatalf("lost panel update or falsely confirmed cancellation: %s", codes)
			}
			if topic := h.session.homeworkTopic.Load(); old.ctx.Err() == nil || old.announcement.Err() == nil || topic == nil || topic.ref != (homework.Ref{}) {
				t.Fatal("disappeared materials still own the old hint or the next utterance")
			}
			h.session.mu.Lock()
			leaked := len(h.session.history) > 0
			h.session.mu.Unlock()
			if leaked || len(h.requests) != 0 {
				t.Fatal("invalidated input went to another model")
			}
			h.ask("chat", "讲个故事")
			h.classify("讲个故事", "ordinary")
			h.expectOrdinary(ordinary, "讲个故事")
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkFollowUpDecisionWhileCapturing(t *testing.T) {
	for _, next := range []string{"empty", "valid", "revoke", "replace"} {
		t.Run(next, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ref := h.submit(homeworkHint)
			h.play(h.speech())
			h.playback(homework.Played)
			s := h.session
			h.ask("cancel", "private-取消这道题")
			selector := h.selector("private-取消这道题")
			s.mu.Lock()
			original := s.lastInput
			s.mu.Unlock()
			h.capture("new")
			h.decide(selector, `{"intent":"cancel"}`, "completed")
			deadline := time.Now().Add(3 * time.Second)
			for {
				s.mu.Lock()
				held := s.heldHomework == original && original.resumeIntent != nil && !original.retired
				lost := original.retired || s.lastInput == original || len(s.history) != 1
				s.mu.Unlock()
				if held {
					break
				}
				if lost || time.Now().After(deadline) {
					t.Fatal("classification did not yield to the newer capture")
				}
				runtime.Gosched()
			}
			if task, err := h.app.homework.store.Current(h.scope); err != nil || task.Status != homework.Ready || len(h.requests) > 0 {
				t.Fatal("canceled or spoke during an undecided capture")
			}
			switch next {
			case "empty":
				h.final("new", "")
				ws, data := h.privateReply()
				if data["intent"] != "cancel" || h.waitStatus("canceled")["status"] != "canceled" {
					t.Fatal("did not resume after the invalid capture")
				}
				if codes := strings.Join(h.statusFrames(), ","); !strings.Contains(codes, "homework_changed") {
					t.Fatal("missing resumed cancellation status")
				}
				h.play(ws)
			case "valid":
				h.final("new", "private-进度")
				h.classify("private-进度", "progress")
				ws, data := h.privateReply()
				if data["status"] != homework.Ready {
					t.Fatal("superseded cancellation defeated a valid question")
				}
				h.play(ws)
			case "revoke":
				h.app.mu.Lock()
				h.app.leases[h.id].revoked = true
				h.app.mu.Unlock()
				h.final("new", "")
				h.waitInputRetired()
				if task, err := h.app.homework.store.Current(h.scope); err != nil || task.Status != homework.Ready {
					t.Fatal("resumed a revoked cancellation")
				}
			case "replace":
				req := h.request("POST", "/homework", homeworkRef(ref))
				req.Header.Set("X-Homework-Request", hwSecond)
				h.do(req, 200)
				call := nextHomeworkCall(t, h.calls, hwSecond)
				h.final("new", "")
				call.result <- homeworkHint
				h.play(h.speech())
				h.playback(homework.Played)
			}
			s.mu.Lock()
			if s.heldHomework != nil || !original.retired || original.pcm != nil || original.resumeIntent != nil {
				t.Error("old input retained after the decision")
			}
			s.mu.Unlock()
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkFollowUpUnresolvedCaptureLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewSession(nil, Config{}, t.TempDir(), nil)
		defer s.cancel()
		prev := &pendingInput{homework: &homeworkTopic{ctx: s.ctx}, pcm: []byte{1, 2}}
		newer := &pendingInput{}
		s.heldHomework, s.lastInput = prev, newer
		done := make(chan struct{})
		go func() {
			s.mu.Lock()
			s.waitHomeworkInputLocked(prev)
			s.mu.Unlock()
			close(done)
		}()
		synctest.Wait()
		s.mu.Lock()
		waiting := !closed(done) && !prev.retired && prev.resumeIntent != nil
		s.mu.Unlock()
		if !waiting {
			t.Fatal("did not wait for the competing capture")
		}
		// The fake clock advances to the capture limit only while all
		// goroutines are blocked. No wall clock sleep or speculative reply.
		<-done
		if s.heldHomework != nil || !prev.retired || prev.pcm != nil || s.lastInput != newer {
			t.Fatal("unbounded parked input, or retired the newer capture")
		}
	})
}

func TestHomeworkFollowUpWriteFailure(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	ref := h.submit(homeworkHint)
	h.play(h.speech())
	h.playback(homework.Played)
	text := "private-" + strings.Repeat("问", 1025)
	h.ask("invalid", text)
	h.classify(text, "explain")
	if codes := strings.Join(h.statusFrames(), ","); codes != "listening,thinking,turn_failed" {
		t.Fatalf("writing failure still produced a model request: %s", codes)
	}
	task, err := h.app.homework.store.Current(h.scope)
	if err != nil || len(task.FollowUps) > 0 || task.Ref != ref || len(h.requests) > 0 {
		t.Fatal("failed write spoke or changed a task")
	}
	h.disconnect()
	h.noPrivateRecords()
}
