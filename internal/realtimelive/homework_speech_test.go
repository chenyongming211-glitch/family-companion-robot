package realtimelive

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"familyrobot/internal/homework"
	"familyrobot/internal/realtimestate"
	"github.com/gorilla/websocket"
)

type homeworkSpeechRequest struct {
	upstream *websocket.Conn
	settings map[string]any
	item     map[string]any
}

type homeworkSpeechClient struct {
	*homeworkClient
	session  *Session
	scope    homework.Scope
	calls    <-chan homeworkCall
	requests chan homeworkSpeechRequest
}

func newHomeworkSpeechClient(t *testing.T, route string, panel bool) *homeworkSpeechClient {
	c := newHomeworkClient(t)
	h := setupHomeworkSpeech(t, c, route)
	c.connect(true)
	if panel {
		c.waitStatus("empty")
	}
	h.session, h.scope = c.app.homeworkSession(c.request("GET", "/homework", ""))
	if h.session == nil {
		t.Fatal("missing registered session")
	}
	return h
}

func setupHomeworkSpeech(t *testing.T, c *homeworkClient, route string) *homeworkSpeechClient {
	h := &homeworkSpeechClient{homeworkClient: c, calls: c.calls(), requests: make(chan homeworkSpeechRequest, 4)}
	var err error
	c.app.product, err = realtimestate.LoadProduct("../../config/product-identity.json")
	if err != nil {
		t.Fatal(err)
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		ws.WriteJSON(map[string]string{"type": "session.created"})
		var settings, item map[string]any
		for {
			var event map[string]any
			if ws.ReadJSON(&event) != nil {
				return
			}
			switch event["type"] {
			case "session.update":
				settings = object(event["session"])
				ws.WriteJSON(map[string]any{"type": "session.updated", "session": map[string]bool{"enable_search": false}})
			case "conversation.item.create":
				item = object(event["item"])
			case "response.create":
				h.requests <- homeworkSpeechRequest{ws, settings, item}
			}
		}
	}))
	t.Cleanup(provider.Close)
	search := true
	c.app.cfg.URL = "ws" + strings.TrimPrefix(provider.URL, "http")
	c.app.cfg.Voice = "test-voice"
	c.app.cfg.Search = &search
	c.app.cfg.VoiceRouteForDevice = func(string) (string, error) { return route, nil }
	return h
}

func (h *homeworkSpeechClient) submit(answer homework.Analysis) homework.Ref {
	h.t.Helper()
	h.do(h.request("POST", "/homework", ""), 200)
	call := nextHomeworkCall(h.t, h.calls, hwFirst)
	call.result <- answer
	return call.ref
}

func (h *homeworkSpeechClient) speech() *websocket.Conn {
	return h.expectSpeech("")
}

func (h *homeworkSpeechClient) expectSpeech(spokenClarification string) *websocket.Conn {
	h.t.Helper()
	select {
	case req := <-h.requests:
		settings := req.settings
		if settings["enable_search"] != false || settings["tools"] != nil || object(object(settings["audio"])["output"])["voice"] != "test-voice" {
			h.t.Fatal("explanation did not use the current voice with tools and search disabled")
		}
		task, err := h.service().store.Current(h.scope)
		if err != nil || task.Playback != "claimed" {
			h.t.Fatal("voice requested before durable claim")
		}
		text, _ := settings["instructions"].(string)
		if !strings.Contains(text, "小满") || !strings.Contains(text, "补拍") || strings.Contains(text, "private") || strings.Contains(text, "unrelated") {
			h.t.Fatal("unexpected instructions or private study material mixed into instructions")
		}
		content, ok := req.item["content"].([]any)
		if !ok || len(content) != 1 || req.item["role"] != "user" {
			h.t.Fatal("expected one isolated data item")
		}
		var input map[string]string
		raw, _ := object(content[0])["text"].(string)
		if json.Unmarshal([]byte(raw), &input) != nil || len(input) != 2 || input["verdict"] != task.Analysis.Verdict ||
			input["hint"] != task.Analysis.Hint || input["clarification"] != spokenClarification {
			h.t.Fatal("first hint must contain only the verdict and a single hint or retake question")
		}
		if !strings.Contains(text, "算式") || !strings.Contains(text, "结果") || !strings.Contains(text, "续答") {
			h.t.Fatal("first hint must rule out solving the problem")
		}
		if task.Status == homework.Retake && (!strings.Contains(text, "只问缺失的信息") || !strings.Contains(text, "不照读占位符")) {
			h.t.Fatal("retake prompt must describe missing details without reading placeholders")
		}
		return req.upstream
	case <-time.After(3 * time.Second):
		h.t.Fatal("saved Mac result never reached the voice model")
		return nil
	}
}

func sendHomeworkAudio(t *testing.T, conn *websocket.Conn, packets int, complete bool) {
	t.Helper()
	for _, event := range []map[string]any{
		{"type": "response.created", "response": map[string]string{"id": "hint"}},
		{"type": "response.audio_transcript.done", "response_id": "hint", "transcript": "private-spoken-hint"},
		{"type": "response.audio.delta", "response_id": "hint", "delta": base64.StdEncoding.EncodeToString(make([]byte, 2880*packets))},
	} {
		if err := conn.WriteJSON(event); err != nil {
			t.Fatal(err)
		}
	}
	if complete {
		if err := conn.WriteJSON(map[string]any{"type": "response.done", "response": map[string]string{"id": "hint", "status": "completed"}}); err != nil {
			t.Fatal(err)
		}
	}
}

func (h *homeworkSpeechClient) readAudio(terminal string) (int64, int64) {
	h.t.Helper()
	var id, sent int64
	h.ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		kind, b, err := h.ws.ReadMessage()
		if err != nil {
			h.t.Fatal(err)
		}
		if kind == websocket.BinaryMessage {
			if len(b) <= 4 || id == 0 || int64(binary.BigEndian.Uint32(b)) != id {
				h.t.Fatal("bad audio packet")
			}
			sent += 1440
			if terminal == "packet" {
				return id, sent
			}
			continue
		}
		event, err := decodeObject(b)
		if err != nil || event["session_id"] != h.sessionID || strings.Contains(string(b), "private") {
			h.t.Fatal("bad scope or private transcript in wire event")
		}
		switch event["type"] {
		case "begin":
			id, _ = wireInteger(event["id"])
		case "status":
			if event["code"] == "homework_changed" {
				h.t.Fatal("unexpected homework change notification")
			}
			if event["code"] == "turn_failed" {
				h.t.Fatal("voice failed")
			}
		case terminal:
			endID, _ := wireInteger(event["id"])
			if id != endID || sent == 0 {
				h.t.Fatal("empty or mismatched presentation")
			}
			return id, sent
		default:
			h.t.Fatalf("unexpected event %v", event["type"])
		}
	}
}

func (h *homeworkSpeechClient) receipt(id, completed, accepted int64, terminal string) {
	h.t.Helper()
	if err := h.ws.WriteJSON(map[string]any{"type": "receipt", "session_id": h.sessionID, "id": id, "completed": completed, "accepted": accepted, "basis": "CoreAudio_dataPlayedBack", "terminal": terminal}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *homeworkSpeechClient) playback(want string) homework.Task {
	h.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		task, err := h.service().store.Current(h.scope)
		if err != nil {
			h.t.Fatal(err)
		}
		if task.Playback == want {
			return task
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("playback=%q want %q", task.Playback, want)
		}
	}
}

var homeworkHint = homework.Analysis{Problem: "private-24分给4组", Answer: "24×4", KeyFacts: "24是总数", Verdict: "incorrect", Reason: "平均分", Hint: "private-先想想总数"}

func TestHomeworkSpeechOneClaimAndPlayback(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	ref := h.submit(homeworkHint)
	sendHomeworkAudio(t, h.speech(), 2, true)
	id, sent := h.readAudio("end")
	if task, err := h.app.homework.store.Current(h.scope); err != nil || task.Playback != "claimed" {
		t.Fatal("sending is not playback")
	}
	h.receipt(id, 0, sent, "progress")
	h.receipt(id, 1440, sent, "progress")
	h.playback(homework.Started)
	h.receipt(id, sent, sent, "played")
	task := h.playback(homework.Played)
	if task.Ref != ref || task.Analysis != homeworkHint {
		t.Fatal("playback changed saved analysis")
	}
	if _, err := h.app.homework.store.Claim(h.scope, ref); err != homework.ErrStale {
		t.Fatal("replayed claim")
	}
	h.disconnect()
	if err := filepath.WalkDir(h.session.directory, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b), "private-") {
			t.Fatalf("study material leaked to %s", entry.Name())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHomeworkSpeechWaitsForInputAndPlayback(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	s := h.session
	old := s.addTurn()
	s.mu.Lock()
	old.turn.User = "unrelated-user"
	old.turn.Begun, old.turn.Ended = true, true
	old.turn.Sent, old.turn.Accepted, old.turn.Completed = 1440, 1440, 1440
	close(old.done)
	if s.homeworkIdleLocked() {
		t.Error("all progress without played released the Mac player")
	}
	s.output = nil
	if s.homeworkIdleLocked() {
		t.Error("detached playback still awaits its receipt")
	}
	old.turn.SealForDrain()
	s.mu.Unlock()
	for _, terminal := range []string{"played", "drained"} {
		if err := s.receiveReceipt(map[string]any{"id": int64(1), "completed": int64(1440), "accepted": int64(1440), "basis": "CoreAudio_dataPlayedBack", "terminal": terminal}); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		if s.homeworkIdleLocked() != (terminal == "drained") {
			t.Error("played arrived before outstanding drain")
		}
		s.mu.Unlock()
	}
	if err := s.startInput(map[string]any{"item_id": "talk"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	_ = s.ring.Append(make([]byte, 640))
	s.mu.Unlock()
	if err := s.stopInput(map[string]any{"item_id": "talk"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	if s.lastInput == nil || !s.lastInput.ended || s.homeworkIdleLocked() {
		t.Error("pending final transcript counted as idle")
	}
	s.mu.Unlock()
	h.submit(homeworkHint)
	h.waitStatus("ready")
	if task, err := h.app.homework.store.Current(h.scope); err != nil || task.Playback != "waiting" {
		t.Fatal("claimed during unresolved input")
	}
	if err := s.finishInput(map[string]any{"item_id": "talk", "transcript": ""}); err != nil {
		t.Fatal(err)
	}
	sendHomeworkAudio(t, h.speech(), 1, true)
	id, sent := h.readAudio("end")
	if id <= old.turn.ID {
		t.Fatal("reused prior id")
	}
	h.receipt(id, sent, sent, "played")
	h.playback(homework.Played)
	next := s.addTurn()
	history, err := s.settle(next.ctx, next)
	var data realtimestate.ConversationState
	if err != nil || json.Unmarshal([]byte(history), &data) != nil || len(data.RecentTurns) != 1 || data.RecentTurns[0].User != "unrelated-user" {
		t.Fatal("ordinary conversation did not isolate the explanation")
	}
}

func TestHomeworkSpeechOnlyInitiatingMac(t *testing.T) {
	for _, route := range []string{"A", "B", "C"} {
		t.Run(route, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, route, false)
			s := h.session
			if (s.homeworkReady != nil) != (route == "C") {
				t.Fatal("automatic delivery enabled on wrong route")
			}
			// Inspect the acceptance boundary without introducing a timer race
			// between HTTP completion, a panel GET and the asynchronous worker.
			worker := homeworkService{ctx: s.ctx, jobs: make(chan homeworkJob, 1)}
			worker.replace(h.scope, homework.Ref{}, s)
			if (<-worker.jobs).session != nil {
				t.Fatal("voice-only upload acquired a delivery session")
			}
			h.waitStatus("empty")
			worker.replace(h.scope, homework.Ref{}, s)
			job := <-worker.jobs
			if (job.session == s) != (route == "C") {
				t.Fatal("panel attached wrong recipient")
			}
			worker.cancel()
		})
	}
	t.Run("reconnect", func(t *testing.T) {
		h := newHomeworkSpeechClient(t, "C", true)
		h.do(h.request("POST", "/homework", ""), 200)
		call := nextHomeworkCall(t, h.calls, hwFirst)
		h.disconnect()
		h.connect(true)
		h.do(h.request("GET", "/homework", ""), 200)
		call.result <- homeworkHint
		h.waitStatus("ready")
		if h.session.homeworkActive() {
			t.Fatal("new lease revived previous speaker")
		}
		if task, err := h.app.homework.store.Current(h.scope); err != nil || task.Playback != "waiting" {
			t.Fatal("reconnect auto-claimed earlier work")
		}
	})
}

func TestHomeworkSpeechStopsSending(t *testing.T) {
	for _, action := range []string{"interrupt", "cancel", "clear", "replace", "disconnect", "revoke"} {
		t.Run(action, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ref := homeworkRef(h.submit(homeworkHint))
			ws := h.speech()
			sendHomeworkAudio(t, ws, 1, false)
			id, sent := h.readAudio("packet")
			s := h.session
			s.mu.Lock()
			rt := s.output
			s.mu.Unlock()
			if rt == nil || rt.asr != nil {
				t.Fatal("private audio entered the ordinary output recognizer")
			}
			switch action {
			case "interrupt":
				if err := s.startInput(map[string]any{"item_id": "stop"}); err != nil {
					t.Fatal(err)
				}
				if err := s.previewInput(map[string]any{"item_id": "stop", "text": "等等"}); err != nil {
					t.Fatal(err)
				}
			case "cancel":
				h.do(h.request("POST", "/homework/cancel", ref), 200)
			case "clear":
				h.do(h.request("DELETE", "/homework", ref), 200)
			case "replace":
				r := h.request("POST", "/homework", ref)
				r.Header.Set("X-Homework-Request", hwSecond)
				h.do(r, 200)
				nextHomeworkCall(t, h.calls, hwSecond).result <- homework.Analysis{Verdict: "insufficient", Reason: "private-blur", Clarification: "请确认■处的组数，或补拍被遮挡的数字。"}
				if h.waitStatus("retake")["clarification"] != "请确认■处的组数，或补拍被遮挡的数字。" {
					t.Fatal("spoken wording changed the visible clarification")
				}
			case "disconnect":
				h.disconnect()
				h.playback(homework.Unknown)
				return
			case "revoke":
				h.receipt(id, sent, sent, "progress")
				h.playback(homework.Started)
				h.app.mu.Lock()
				h.app.leases[h.id].revoked = true
				h.app.mu.Unlock()
				if ok, _ := s.binary(rt, []byte{1}); ok {
					t.Fatal("sent after lease withdrawal")
				}
				ws.WriteJSON(map[string]any{"type": "response.audio.delta", "response_id": "hint", "delta": base64.StdEncoding.EncodeToString(make([]byte, 2880))})
			}
			var drain map[string]any
			if err := h.ws.ReadJSON(&drain); err != nil || drain["type"] != "drain" || drain["id"] != float64(id) || drain["sent"] != float64(sent) {
				t.Fatalf("withdrawal did not seal exactly the old packets: %v", err)
			}
			h.receipt(id, sent, sent, "drained")
			select {
			case <-rt.turn.DrainDone:
			case <-time.After(3 * time.Second):
				t.Fatal("drain not settled")
			}
			if ok, _ := s.binary(rt, []byte{1}); ok {
				t.Fatal("sent after withdrawal")
			}
			switch action {
			case "interrupt", "revoke":
				task := h.playback(homework.Unknown)
				if task.Status != homework.Ready || task.Analysis != homeworkHint {
					t.Fatal("interruption discarded analysis")
				}
				if _, err := h.app.homework.store.Claim(h.scope, task.Ref); err != homework.ErrStale {
					t.Fatal("interruption rearmed explanation")
				}
			case "replace":
				sendHomeworkAudio(t, h.expectSpeech("请确认黑色方块处的组数，或补拍被遮挡的数字。"), 1, true)
				newID, n := h.readAudio("end")
				if newID == id {
					t.Fatal("replacement reused the old playback identity")
				}
				h.receipt(newID, n, n, "played")
				if task := h.playback(homework.Played); task.RequestID != hwSecond || task.Status != homework.Retake {
					t.Fatal("old playback attached to new work")
				}
			case "clear":
				h.waitStatus("empty")
			case "cancel":
				h.waitStatus("canceled")
			}
		})
	}
}

func TestHomeworkSpeechRevokedBeforeReceipt(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	s := h.session
	// Apply the exact receipt synchronously before the connection teardown.
	rt := s.addTurn()
	s.mu.Lock()
	rt.turn.Sent, rt.turn.Begun, rt.turn.Ended = 1440, true, true
	rt.homeworkAllowed = s.homeworkActive
	s.mu.Unlock()
	h.app.mu.Lock()
	h.app.leases[h.id].revoked = true
	h.app.mu.Unlock()
	if err := s.receiveReceipt(map[string]any{"id": rt.turn.ID, "completed": int64(1440), "accepted": int64(1440), "basis": "CoreAudio_dataPlayedBack", "terminal": "played"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if rt.homeworkPlayed || !rt.turn.PlaybackFinal {
		t.Fatal("revoked receipt counted as homework playback")
	}

}

func TestHomeworkSpeechFailureLeavesVoiceRunning(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	h.submit(homeworkHint)
	if err := h.speech().WriteJSON(map[string]string{"type": "error", "message": "private-provider-error"}); err != nil {
		t.Fatal(err)
	}
	h.playback(homework.Unknown)
	h.waitStatus("ready")
	s := h.session
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil || !s.homeworkIdleLocked() || s.terminalFailure() != "" {
		t.Error("provider failure stranded the voice session")
	}
}

func TestHomeworkSpeechShutdown(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	h.submit(homeworkHint)
	sendHomeworkAudio(t, h.speech(), 1, true)
	id, sent := h.readAudio("end")
	h.receipt(id, 1440, sent, "progress")
	h.playback(homework.Started)
	if err := h.app.CloseActive(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, err := homework.Open(filepath.Join(h.app.root, ".homework"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if task, err := store.Current(h.scope); err != nil || task.Playback != homework.Unknown {
		t.Fatalf("shutdown lost final uncertainty: %q %v", task.Playback, err)
	}
}

func TestHomeworkSpeechStoreLifetime(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".homework")
	synctest.Test(t, func(t *testing.T) {
		h, err := openHomework(Config{HomeworkDevice: "test", URL: "wss://dashscope.aliyuncs.com", Key: "synthetic"}, dir)
		if err != nil {
			t.Fatal(err)
		}
		// Hold the last playback write across the analysis worker's exit.
		h.speech.Add(1)
		done := make(chan error, 1)
		go func() { done <- h.close() }()
		synctest.Wait()
		if _, err := h.store.Current(homework.Scope{Owner: "test", Device: "test"}); err != homework.ErrNotFound {
			t.Errorf("store closed before playback settlement: %v", err)
		}
		h.speech.Done()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestHomeworkSpeechNoSubmissionAfterHandshake(t *testing.T) {
	server, client := testSocket(t)
	n := NewNative(Config{Synthetic: true}, t.TempDir())
	n.conn = server
	if err := n.streamText(t.Context(), "private-photo", nil, func() bool { return false }); err != context.Canceled {
		t.Fatal("revoked after handshake but before submission")
	}
	if err := server.WriteJSON(map[string]string{"type": "done"}); err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := client.ReadJSON(&event); err != nil || event["type"] != "done" {
		t.Fatal("withdrawn task sent to provider")
	}
}

func TestHomeworkSpeechMemoryIsolation(t *testing.T) {
	s := NewSession(nil, Config{}, t.TempDir(), nil)
	defer s.cancel()
	s.memory = &sessionMemory{}
	s.rec.owner.SessionID = strings.Repeat("a", 32)
	s.addTurn().turn.User = "ordinary"
	rt := s.addTurn()
	rt.homeworkAllowed = func() bool { return true }
	// Even an accidentally populated reference cannot become recall data.
	rt.turn.User, rt.turn.Generated = "private-input", "private-spoken-hint"
	rt.turn.Sent, rt.turn.Completed, rt.turn.Ended = 1440, 1440, true
	if data := s.memorySnapshotLocked(); len(data.Turns) != 1 || data.Turns[0].User != "ordinary" {
		t.Fatal("private turn entered recoverable memory")
	}
}

func TestHomeworkProgressEligibility(t *testing.T) {
	s := NewSession(nil, Config{}, t.TempDir(), nil)
	defer s.cancel()
	old := s.addTurn()
	s.mu.Lock()
	defer s.mu.Unlock()
	topic := &homeworkTopic{}
	old.homeworkFor = topic
	if s.pendingHomeworkProgressLocked(topic) != nil {
		t.Fatal("ordinary reply eligible for replacement")
	}
	old.homeworkPendingProgress = true
	if s.pendingHomeworkProgressLocked(topic) != old {
		t.Fatal("unspoken progress not eligible")
	}
	if s.pendingHomeworkProgressLocked(&homeworkTopic{}) != nil {
		t.Fatal("different worksheet eligible for replacement")
	}
	s.lastInput = &pendingInput{}
	if s.pendingHomeworkProgressLocked(topic) != nil {
		t.Fatal("progress replaced during new input")
	}
	s.lastInput = nil
	old.turn.Begun = true
	if s.pendingHomeworkProgressLocked(topic) != nil {
		t.Fatal("started reply eligible for replacement")
	}
}

func TestHomeworkSpeechSupersedesPending(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		t.Run(terminal, func(t *testing.T) {
			h := guidanceClient(t, terminal)
			first := h.submit(homeworkHint)
			h.play(h.speech())
			h.playback(homework.Played)
			panel := h.revision("correction", oralSix, homework.OralAnswer)
			call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
			h.ask("progress", "private-检查好了吗")
			h.classify("private-检查好了吗", "progress")
			// Hold the model's first audio packet until the analysis finishes.
			_, data := h.privateReply()
			s := h.session
			s.mu.Lock()
			old := s.output
			s.mu.Unlock()
			if old == nil || data["status"] != homework.Pending {
				t.Fatal("missing in-flight progress reply")
			}
			answer := homeworkHint
			answer.Answer, answer.Verdict, answer.Hint = "6", homework.VerdictCorrect, "private-答对了"
			call.result <- answer
			h.waitStatus(homework.Ready)
			select {
			case <-old.done:
			case <-time.After(3 * time.Second):
				t.Fatal("saved correction blocked behind unspoken progress")
			}
			hint := h.play(h.speech())
			task := h.playback(homework.Played)
			s.mu.Lock()
			if !old.turn.Cut || old.turn.Begun || old.turn.Sent != 0 || old.homeworkPlayed || hint.turn.ID <= old.turn.ID {
				t.Error("obsolete progress played or its turn was reused")
			}
			s.mu.Unlock()
			if task.Ref != call.ref || task.PhotoID != first.Token || task.Analysis != answer || len(h.calls) != 0 {
				t.Fatal("handoff changed or rechecked the corrected worksheet")
			}
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkSpeechInterruptedHandoff(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		for _, action := range []string{"clear", "model_error"} {
			t.Run(terminal+"/"+action, func(t *testing.T) {
				h := guidanceClient(t, terminal)
				h.do(h.request("POST", "/homework", ""), 200)
				call := nextHomeworkCall(t, h.calls, hwFirst)
				h.ask("explain", "private-讲讲这一步")
				h.classify("private-讲讲这一步", "explain")
				h.privateReply()
				call.result <- homeworkHint
				voice := h.speech() // First hint claimed but not yet audible.
				if action == "clear" {
					h.do(h.request("DELETE", "/homework", homeworkRef(call.ref)), 200)
					h.waitStatus("empty")
				} else {
					voice.Close()
					h.playback(homework.Unknown)
				}
				if got := strings.Join(h.statusFrames(), ","); got != "listening,thinking,homework_idle" {
					t.Fatalf("interrupted handoff left the client thinking: %s", got)
				}
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

func TestHomeworkProgressRequiresClaim(t *testing.T) {
	h := guidanceClient(t, "mac")
	h.do(h.request("POST", "/homework", ""), 200)
	call := nextHomeworkCall(t, h.calls, hwFirst)
	h.ask("explain", "private-讲一下")
	h.classify("private-讲一下", "explain")
	voice, _ := h.privateReply()
	// A notification alone is not proof that a playable result exists.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	h.session.explainHomework(h.service().store, homeworkJob{ctx: ctx, ref: call.ref, scope: h.scope, session: h.session})
	h.session.mu.Lock()
	active := h.session.output != nil && h.session.output.ctx.Err() == nil
	h.session.mu.Unlock()
	if !active || ctx.Err() != nil {
		t.Fatal("unclaimable result displaced the pending reply")
	}
	h.play(voice)
	call.result <- homeworkHint
	h.play(h.speech())
	h.playback(homework.Played)
	h.disconnect()
	h.noPrivateRecords()
}

// A pending answer can become obsolete without changing the photo or ref.
// Hold its first packet until the stored result has settled.
func TestHomeworkSpeechProgressBeforeFirstPacket(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		for _, status := range []string{homework.Failed, homework.Unknown, homework.Ready, homework.Retake} {
			t.Run(terminal+"/"+status, func(t *testing.T) {
				h := guidanceClient(t, terminal)
				analyze := h.service().analyze
				h.service().analyze = func(ctx context.Context, store *homework.Store, scope homework.Scope, ref homework.Ref) (homework.Analysis, error) {
					a, err := analyze(ctx, store, scope, ref)
					if ref.Version == 2 {
						switch status {
						case homework.Failed:
							return homework.Analysis{}, homework.ErrVisionFailed
						case homework.Unknown:
							return homework.Analysis{}, homework.ErrVisionUnknown
						}
					}
					return a, err
				}
				first := h.submit(homeworkHint)
				h.play(h.speech())
				h.playback(homework.Played)
				panel := h.revision("correction", oralSix, homework.OralAnswer)
				call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
				if status == homework.Ready || status == homework.Retake {
					// Explicit stop silences automatic explanation, not the visual check.
					h.ask("stop", "private-先别讲")
					h.classify("private-先别讲", "stop")
					h.statusFrames()
				}
				h.ask("waiting", "private-检查好了吗")
				h.classify("private-检查好了吗", "progress")
				voice, data := h.privateReply()
				s := h.session
				s.mu.Lock()
				progress := s.output
				s.mu.Unlock()
				if progress == nil || data["status"] != homework.Pending {
					t.Fatal("expected an unstarted pending progress reply")
				}
				answer := homeworkHint
				if status == homework.Retake {
					answer = homework.Analysis{Verdict: homework.VerdictInsufficient, Reason: "private-blur", Clarification: "请拍清第二个数。"}
				}
				call.result <- answer
				if got := h.waitStatus(status); got["ref"] != homeworkRef(call.ref) || got["photo_id"] != first.Token || got["answer_source"] != "oral" {
					t.Fatal("result lost the original photo or spoken correction")
				}
				sendHomeworkAudio(t, voice, 1, true)
				select {
				case <-progress.done:
				case <-time.After(3 * time.Second):
					t.Fatal("stale progress never retired")
				}
				s.mu.Lock()
				stale := progress.turn.Begun || progress.turn.Sent != 0 || !progress.turn.Cut || s.output == progress
				s.mu.Unlock()
				if stale {
					t.Fatal("obsolete pending progress reached playback")
				}
				if got := strings.Join(h.statusFrames(), ","); got != "listening,thinking,homework_changed,homework_idle" {
					t.Fatalf("expected a single refresh and idle, got %q", got)
				}
				h.guidance("progress", "private-现在呢", status)
				if got := h.waitStatus(status); got["ref"] != homeworkRef(call.ref) || len(h.calls) != 0 || len(h.requests) != 0 {
					t.Fatal("progress changed the revision, retried grading or started another reply")
				}
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

// A request to show new work is not a report of the old check's progress.
func TestHomeworkSpeechKeepResubmitBeforeFirstPacket(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		t.Run(terminal, func(t *testing.T) {
			h := guidanceClient(t, terminal)
			h.do(h.request("POST", "/homework", ""), 200)
			call := nextHomeworkCall(t, h.calls, hwFirst)
			h.ask("new", "private-我在纸上改好了")
			h.classify("private-我在纸上改好了", "resubmit")
			voice, data := h.privateReply()
			if data["intent"] != "resubmit" || data["status"] != nil {
				t.Fatal("expected a request for the new answer")
			}
			call.result <- homeworkHint
			h.waitStatus(homework.Ready)
			h.play(voice)
			if len(h.calls) != 0 || len(h.requests) != 0 {
				t.Fatal("resubmission guidance triggered grading or an unsolicited hint")
			}
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkSpeechKeepsStartedProgress(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		t.Run(terminal, func(t *testing.T) {
			h := guidanceClient(t, terminal)
			h.do(h.request("POST", "/homework", ""), 200)
			call := nextHomeworkCall(t, h.calls, hwFirst)
			h.ask("repeat", "private-再说一遍")
			h.classify("private-再说一遍", "repeat")
			voice, data := h.privateReply()
			if data["status"] != homework.Pending {
				t.Fatal("expected progress while waiting for analysis")
			}
			sendHomeworkAudio(t, voice, 1, true)
			id, n := h.readAudio("end")
			const question = "请拍清题目的第二个数。"
			call.result <- homework.Analysis{Verdict: homework.VerdictInsufficient, Reason: "private-看不清", Clarification: question}
			h.waitStatus(homework.Retake)
			h.confirmPlayed(id, n)
			h.play(h.expectSpeech(question))
			h.playback(homework.Played)
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkSpeechDefersFirstPacket(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	h.submit(homeworkHint)
	upstream := h.speech()
	s := h.session
	s.mu.Lock()
	if s.output != nil || len(s.history) != 0 {
		t.Error("model handshake occupied the turn before any audio")
	}
	s.mu.Unlock()
	if err := s.startInput(map[string]any{"item_id": "busy"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	_ = s.ring.Append(make([]byte, 640))
	inputID := s.lastInput.id
	s.mu.Unlock()
	if err := s.stopInput(map[string]any{"item_id": "busy"}); err != nil {
		t.Fatal(err)
	}
	sendHomeworkAudio(t, upstream, 1, true)
	if err := s.finishInput(map[string]any{"item_id": "busy", "transcript": ""}); err != nil {
		t.Fatal(err)
	}
	id, n := h.readAudio("end")
	if id <= inputID {
		t.Fatal("first packet reused a turn reserved before the input")
	}
	h.receipt(id, n, n, "played")
	h.playback(homework.Played)
}

func TestHomeworkSpeechWithdrawBeforeAudio(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		for _, phase := range []string{"claim", "hint", "follow"} {
			for _, loss := range []string{"expired", "missing"} {
				t.Run(terminal+"/"+phase+"/"+loss, func(t *testing.T) {
					h := guidanceClient(t, terminal)
					var ref homework.Ref
					var voice *websocket.Conn
					if phase == "claim" {
						// Install without a worker so a failed claim can be checked synchronously.
						store := h.service().store
						task, _, err := store.Accept(h.scope, homework.Submission{TaskID: hwTask, RequestID: hwFirst, Photo: h.photo})
						if err != nil {
							t.Fatal(err)
						}
						ref = task.Ref
						if err := store.Complete(h.scope, ref, homeworkHint, nil); err != nil {
							t.Fatal(err)
						}
					} else {
						ref = h.submit(homeworkHint)
						voice = h.speech()
						if phase == "follow" {
							h.play(voice)
							h.playback(homework.Played)
							h.ask("follow", "private-这一步")
							h.classify("private-这一步", "explain")
							voice, _ = h.privateReply()
						}
					}
					h.waitStatus("ready")
					old := h.session.homeworkTopic.Load()
					h.losePanelPhoto(ref, loss)
					if phase == "claim" {
						h.session.explainHomework(h.service().store, homeworkJob{ctx: t.Context(), ref: ref, scope: h.scope, session: h.session})
						if codes := strings.Join(h.statusFrames(), ","); codes != "homework_changed" {
							t.Fatalf("lost claim did not refresh panel: %s", codes)
						}
					} else {
						sendHomeworkAudio(t, voice, 1, true)
						h.ws.SetReadDeadline(time.Now().Add(3 * time.Second))
						changed, idle := false, false
						for !changed || (phase == "follow" && !idle) {
							var event map[string]any
							if err := h.ws.ReadJSON(&event); err != nil {
								t.Fatal(err)
							}
							if event["type"] != "status" || event["session_id"] != h.sessionID {
								t.Fatalf("withdrawn speech reached client: %v", event["type"])
							}
							switch event["code"] {
							case "homework_changed":
								if changed {
									t.Fatal("duplicate refresh")
								}
								changed = true
							case "homework_idle":
								idle = true
							case "listening", "thinking":
							default:
								t.Fatalf("unexpected status: %v", event["code"])
							}
						}
						if codes := h.statusFrames(); len(codes) != 0 {
							t.Fatalf("extra status after withdrawal: %v", codes)
						}
					}
					if old.ctx.Err() == nil || h.session.homeworkTopic.Load().hasPhoto() || len(h.calls) != 0 || len(h.requests) != 0 {
						t.Fatal("withdrawn task remained eligible or restarted")
					}
					h.disconnect()
					h.noPrivateRecords()
				})
			}
		}
	}
}

func TestHomeworkSpeechFirstPacketRechecksFloor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewSession(nil, Config{}, t.TempDir(), nil)
		defer s.cancel()
		s.homeworkWake = make(chan struct{}, 1)
		rt := s.newLiveTurn(0, time.Now())
		rt.homeworkAllowed = func() bool { return true }
		rt.homeworkBegan = make(chan struct{})
		store, err := homework.Open(filepath.Join(t.TempDir(), "work"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		scope := homework.Scope{Owner: "owner", Device: "device"}
		task, _, err := store.Accept(scope, homework.Submission{TaskID: hwTask, RequestID: hwFirst, Photo: homeworkTestPhoto(t)})
		if err != nil {
			t.Fatal(err)
		}
		s.homeworkReady = make(chan homeworkJob, 1)
		s.homeworkPanel.Store(true)
		s.bindHomework(&homeworkService{store: store}, scope, task)
		rt.homeworkFor = s.homeworkTopic.Load()
		// Simulate a new input arriving during the unlocked storage check.
		arrived := false
		s.homeworkActive = func() bool {
			if !s.mu.TryLock() {
				t.Error("voice lock held during photo check")
				return false
			}
			defer s.mu.Unlock()
			if !arrived {
				arrived = true
				s.lastInput = &pendingInput{id: 2}
			}
			return true
		}
		s.lastInput = &pendingInput{id: 1}
		go func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.startHomeworkLocked(rt)
		}()
		for _, phase := range []string{"speaking", "awaiting final", "answering", "checking photo"} {
			synctest.Wait()
			if closed(rt.homeworkBegan) {
				t.Fatalf("first packet stole the turn while %s", phase)
			}
			s.mu.Lock()
			switch phase {
			case "speaking":
				s.lastInput.ended = true
			case "awaiting final":
				s.discardInputLocked()
				s.seq = 1
				s.activateTurnLocked(1, time.Now())
			case "answering":
				s.output.turn.PlaybackFinal = true
			case "checking photo":
				if !arrived || s.lastInput == nil {
					t.Error("missed input during photo check")
				}
				s.discardInputLocked()
			}
			s.wakeHomework()
			s.mu.Unlock()
		}
		synctest.Wait()
		if !closed(rt.homeworkBegan) || s.output != rt || rt.turn.ID != 2 {
			t.Fatal("queued first packet did not resume after the answer")
		}
	})
}

func TestHomeworkSpeechAmbiguousWrite(t *testing.T) {
	for _, action := range []string{"replace", "clear"} {
		t.Run(action, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ref := h.submit(homeworkHint)
			sendHomeworkAudio(t, h.speech(), 1, false)
			id, n := h.readAudio("packet")
			h.session.mu.Lock()
			rt := h.session.output
			h.session.mu.Unlock()
			files, err := filepath.Glob(filepath.Join(h.app.root, ".homework", "*.jpg"))
			if err != nil || len(files) != 1 {
				t.Fatal("missing original photo")
			}
			orphan := strings.Replace(files[0], ref.Token+".jpg", strings.Repeat("0", 32)+".jpg", 1)
			if err := os.Mkdir(orphan, 0700); err != nil {
				t.Fatal(err)
			}
			child := filepath.Join(orphan, "occupied")
			if err := os.WriteFile(child, []byte("orphan"), 0600); err != nil {
				t.Fatal(err)
			}
			if action == "replace" {
				r := h.request("POST", "/homework", homeworkRef(ref))
				r.Header.Set("X-Homework-Request", hwSecond)
				h.do(r, 503)
			} else {
				h.do(h.request("DELETE", "/homework", homeworkRef(ref)), 503)
			}
			if err := os.Remove(child); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(orphan); err != nil {
				t.Fatal(err)
			}
			if action == "replace" {
				h.waitStatus("unknown")
			} else {
				h.waitStatus("empty")
			}
			if rt.homeworkAllowed() {
				t.Fatal("failed cleanup left superseded work authorized")
			}
			var drain map[string]any
			if err := h.ws.ReadJSON(&drain); err != nil || drain["type"] != "drain" {
				t.Fatal("old audio not drained", err)
			}
			h.receipt(id, n, n, "drained")
		})
	}
}

func TestHomeworkSpeechUnsealedProgressMustDrain(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	s := h.session
	rt := s.addTurn()
	s.mu.Lock()
	rt.homeworkAllowed = s.homeworkActive
	rt.turn.Begun, rt.turn.Sent = true, 1440
	s.mu.Unlock()
	if err := s.receiveReceipt(map[string]any{"id": rt.turn.ID, "accepted": 1440, "completed": 1440, "terminal": "progress", "basis": "CoreAudio_dataPlayedBack"}); err != nil {
		t.Fatal(err)
	}
	close(rt.done) // Provider retired after progress with no end or played.
	if err := s.interruptFrom(rt, "homework_withdrawn"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	sealed := rt.turn.Cut && rt.turn.DrainTarget != nil && *rt.turn.DrainTarget == 1440
	s.mu.Unlock()
	if !sealed {
		t.Fatal("progress on an unsealed hint bypassed drain")
	}
	h.receipt(rt.turn.ID, 1440, 1440, "drained")
	select {
	case <-rt.turn.DrainDone:
	case <-time.After(3 * time.Second):
		t.Fatal("missing drain")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.homeworkIdleLocked() {
		t.Fatal("drained Mac stayed busy")
	}
}

func TestHomeworkSpeechFailurePreservesInput(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	ordinary := h.observeOrdinary()
	h.submit(homeworkHint)
	ws := h.speech()
	sendHomeworkAudio(t, ws, 1, false)
	id, n := h.readAudio("packet")
	s := h.session
	if err := s.startInput(map[string]any{"item_id": "user"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	_ = s.ring.Append(make([]byte, 640))
	in := s.lastInput
	s.mu.Unlock()
	if err := ws.WriteJSON(map[string]string{"type": "error"}); err != nil {
		t.Fatal(err)
	}
	h.playback(homework.Unknown)
	s.mu.Lock()
	preserved := in != nil && s.lastInput == in && !in.retired
	s.mu.Unlock()
	if !preserved {
		t.Fatal("failed explanation discarded an independent input")
	}
	h.receipt(id, n, n, "drained")
	if err := s.stopInput(map[string]any{"item_id": "user"}); err != nil {
		t.Fatal(err)
	}
	if err := s.finishInput(map[string]any{"item_id": "user", "transcript": "我想听故事"}); err != nil {
		t.Fatal(err)
	}
	h.classify("我想听故事", "ordinary")
	h.expectOrdinary(ordinary, "我想听故事")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.output == nil || s.output.turn.User != "我想听故事" {
		t.Fatal("final input not promoted after failure")
	}
}

func TestHomeworkSpeechOpeningEcho(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	h.submit(homeworkHint)
	ws := h.speech()
	for _, event := range []map[string]any{
		{"type": "response.created", "response": map[string]string{"id": "hint"}},
		{"type": "response.audio_transcript.delta", "response_id": "hint", "delta": "先看"},
		{"type": "response.audio_transcript.delta", "response_id": "hint", "delta": "分母，然后想想它们的关系"},
		{"type": "response.audio.delta", "response_id": "hint", "delta": base64.StdEncoding.EncodeToString(make([]byte, 2880))},
	} {
		if err := ws.WriteJSON(event); err != nil {
			t.Fatal(err)
		}
	}
	id, n := h.readAudio("packet")
	s := h.session
	if err := s.receiveReceipt(map[string]any{"id": id, "accepted": n, "completed": n, "terminal": "progress", "basis": "CoreAudio_dataPlayedBack"}); err != nil {
		t.Fatal(err)
	}
	if err := s.startInput(map[string]any{"item_id": "echo"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	_ = s.ring.Append(make([]byte, 640))
	old := s.output
	if s.echoPCM == nil {
		t.Error("private playback lacked the transient PCM reference")
	}
	if len(old.homeworkOpening) > 9 {
		t.Error("private opening reference exceeded the short echo window")
	}
	s.mu.Unlock()
	if err := s.previewInput(map[string]any{"item_id": "echo", "text": "先看分母"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	held := s.output == old && !old.turn.Cut && s.lastInput.lastHeldReason == "suspected_opening_echo" && old.turn.Generated == ""
	s.mu.Unlock()
	if !held {
		t.Fatal("opening echo interrupted the hint or entered public text")
	}
	if err := s.stopInput(map[string]any{"item_id": "echo"}); err != nil {
		t.Fatal(err)
	}
	if err := s.finishInput(map[string]any{"item_id": "echo", "transcript": "先看分母"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	if s.output != old || len(s.history) != 1 || s.lastInput != nil {
		t.Error("opening echo became ordinary input")
	}
	s.mu.Unlock()
	if err := s.startInput(map[string]any{"item_id": "new"}); err != nil {
		t.Fatal(err)
	}
	if err := s.previewInput(map[string]any{"item_id": "new", "text": "我想听故事"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	if !old.turn.Cut || s.echoPCM != nil || len(old.homeworkOpening) != 0 {
		t.Error("real interruption did not retire the hint")
	}
	s.mu.Unlock()
	h.receipt(id, n, n, "drained")
}
