package realtimelive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"familyrobot/internal/homework"
	"familyrobot/internal/realtimestate"
	"familyrobot/internal/reminder"
)

func offeredVoice(t *testing.T, tablet bool) (*homeworkSpeechClient, *tabletAuthority) {
	mac, pad, auth := tabletClients(t)
	c := mac
	if tablet {
		c = pad
	}
	c.app.cfg.ReminderDevice = mac.id
	c.app.cfg.TabletReminders = func() (reminder.Target, error) {
		scope, err := auth.resolve()
		return reminder.Target{Owner: scope.Owner, Device: scope.Device}, err
	}
	if err := c.app.openReminders(); err != nil {
		t.Fatal(err)
	}
	// Register the reminder routes after opting this isolated instance in.
	if !tablet {
		c.server = httptest.NewServer(c.app.Handler())
		t.Cleanup(c.server.Close)
	}
	h := setupHomeworkSpeech(t, c, "C")
	if tablet {
		c.connectTablet(true)
	} else {
		c.connect(true)
	}
	h.session = c.app.activeHomeworkSession(c.id, c.sessionID)
	if h.session == nil {
		t.Fatal("no session")
	}
	h.session.mu.Lock()
	active := h.session.reminderReady
	h.session.mu.Unlock()
	if c.ready["reminders"] != true || active {
		t.Fatal("missing reminder offer or enabled without client consent")
	}
	return h, auth
}

func voiceFixture(t *testing.T, tablet bool) (*homeworkSpeechClient, *tabletAuthority) {
	h, auth := offeredVoice(t, tablet)
	if err := h.ws.WriteJSON(map[string]string{"type": "reminder_ready", "session_id": h.sessionID}); err != nil {
		t.Fatal(err)
	}
	var ev map[string]any
	if err := h.ws.ReadJSON(&ev); err != nil || ev["code"] != "reminder_ready" || ev["session_id"] != h.sessionID {
		t.Fatalf("client capability not bound %v %v", ev, err)
	}
	return h, auth
}

func (h *homeworkSpeechClient) planReminder(id, text, raw, pending string) {
	h.t.Helper()
	h.ask(id, text)
	if h.session.homeworkTopic.Load() != nil {
		req, data := h.nextRequest()
		if data["current_request"] != text || !strings.Contains(fmt.Sprint(req.settings["instructions"]), "提醒") || pending != "" && !strings.Contains(fmt.Sprint(req.settings["instructions"]), "等待确认") {
			h.t.Error("homework router lacks reminder context")
		}
		h.decide(req.upstream, `{"intent":"ordinary"}`, "completed")
	}
	h.chooseReminder(text, raw, pending)
}
func (h *homeworkSpeechClient) chooseReminder(text, raw, pending string) {
	h.t.Helper()
	req, in := h.nextRequest()
	tools, _ := req.settings["tools"].([]any)
	if len(tools) != 1 || object(object(tools[0])["function"])["name"] != "submit_reminder_intent" || len(in) != 3 || in["current_request"] != text || in["pending"] != pending || !strings.HasSuffix(fmt.Sprint(in["now"]), "+08:00") {
		h.t.Fatalf("wrong reminder classifier input %+v", in)
	}
	h.returnReminder(req, raw)
}
func (h *homeworkSpeechClient) returnReminder(req homeworkSpeechRequest, raw string) {
	h.t.Helper()
	call := map[string]any{"type": "function_call", "call_id": "pick", "name": "submit_reminder_intent", "arguments": raw}
	for _, ev := range []map[string]any{
		{"type": "response.created", "response": map[string]string{"id": "route"}},
		{"type": "response.function_call_arguments.done", "response_id": "route", "call_id": "pick", "name": call["name"], "arguments": raw},
		{"type": "response.done", "response": map[string]any{"id": "route", "status": "completed", "output": []any{call}}},
	} {
		if err := req.upstream.WriteJSON(ev); err != nil {
			h.t.Fatal(err)
		}
	}
}
func (h *homeworkSpeechClient) reminderResult(status string, contains ...string) {
	h.t.Helper()
	ws, data := h.privateReply()
	raw, _ := json.Marshal(data)
	if data["status"] != status || strings.Contains(string(raw), "delivery_id") || strings.Contains(string(raw), "request_id") {
		h.t.Fatalf("unexpected reminder reply %s want %s", raw, status)
	}
	for _, word := range contains {
		if !strings.Contains(string(raw), word) {
			h.t.Fatalf("reply missing %q: %s", word, raw)
		}
	}
	h.play(ws)
}
func (h *homeworkSpeechClient) reminders() []reminder.Item {
	h.t.Helper()
	store, who := h.app.remindersFor(h.session.rec.owner)
	rows, err := store.List(who)
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func TestReminderVoiceLifecycle(t *testing.T) {
	for _, tablet := range []bool{false, true} {
		t.Run(fmt.Sprint(tablet), func(t *testing.T) {
			h, _ := voiceFixture(t, tablet)
			if tablet {
				h.waitStatus("empty")
			}
			now := time.Now().UTC()
			due := now.Add(9 * time.Hour).Format("2006-01-02 15:04")
			create := fmt.Sprintf(`{"intent":"create","recipient":"self","time":"%s","text":"private-drink"}`, due)
			h.planReminder("request", "private-create", create, "")
			place := "Mac 窗口"
			if tablet {
				place = "和小满说话"
			}
			h.reminderResult("preview_create", due, "private-drink", "前台", "锁屏", "联网", "退出", place)
			if len(h.reminders()) != 0 {
				t.Fatal("preview scheduled without confirmation")
			}
			h.planReminder("yes", "private-yes", `{"intent":"confirm"}`, "create")
			h.reminderResult("scheduled", due)
			rows := h.reminders()
			if len(rows) != 1 || rows[0].Status != reminder.Scheduled || rows[0].Text != "private-drink" || rows[0].Zone != "Asia/Shanghai" || rows[0].Due.UTC().Format("2006-01-02 15:04") != now.Add(time.Hour).Format("2006-01-02 15:04") {
				t.Fatalf("wrong schedule %v", rows)
			}
			h.planReminder("again", "private-again", create, "")
			h.reminderResult("already_scheduled")
			h.planReminder("list", "private-list", `{"intent":"list"}`, "")
			h.reminderResult("list", "private-drink", "scheduled", due)
			h.planReminder("cancel", "private-cancel", fmt.Sprintf(`{"intent":"cancel","time":"%s"}`, due), "")
			h.reminderResult("preview_cancel", due, "private-drink")
			if h.reminders()[0].Status != reminder.Scheduled {
				t.Fatal("canceled before confirmation")
			}
			h.planReminder("confirm", "private-confirm", `{"intent":"confirm"}`, "cancel")
			h.reminderResult("canceled")
			if rows := h.reminders(); len(rows) != 1 || rows[0].Status != reminder.Canceled {
				t.Fatal("not canceled")
			}
			h.planReminder("stale", "private-stale", `{"intent":"confirm"}`, "")
			h.reminderResult("clarify")
			h.noPrivateRecords()
		})
	}
}

const reminderExample = `{"intent":"create","recipient":"self","time":"2099-11-12 09:05","text":"private-snack"}`

func TestReminderVoicePrivateAdmission(t *testing.T) {
	h, _ := voiceFixture(t, false)
	ordinary := h.observeOrdinary()
	h.planReminder("start", "private-start", reminderExample, "")
	ws, _ := h.privateReply()
	sendHomeworkAudio(t, ws, 1, true)
	id, n := h.readAudio("end")
	h.capture("early")
	if err := h.session.receiveReceipt(map[string]any{"id": id, "accepted": n, "completed": n, "terminal": "played", "basis": "CoreAudio_dataPlayedBack"}); err != nil {
		t.Fatal(err)
	}
	h.final("early", "private-early")
	h.chooseReminder("private-early", `{"intent":"confirm"}`, "")
	h.reminderResult("clarify")
	h.planReminder("fresh", "private-second", reminderExample, "")
	h.reminderResult("preview_create")
	h.planReminder("reject", "private-stop", `{"intent":"decline"}`, "create")
	h.reminderResult("decline")
	h.ask("keep", "private-keep")
	h.capture("noise")
	h.final("noise", "")
	h.chooseReminder("private-keep", reminderExample, "")
	h.reminderResult("preview_create")
	h.planReminder("chat", "讲一个故事", `{"intent":"ordinary"}`, "create")
	h.expectOrdinary(ordinary, "讲一个故事")
	if len(h.reminders()) != 0 {
		t.Fatal("unconfirmed reminder persisted")
	}
	h.disconnect()
	h.noPrivateRecords()
}
func TestReminderVoiceStrictPlan(t *testing.T) {
	now := time.Date(2099, 11, 12, 1, 4, 0, 0, time.UTC)
	for _, raw := range []string{
		`{}`, `{"intent":"list","intent":"ordinary"}`, `{"intent":"ordinary","text":"private-data"}`, `{"intent":"cancel","id":"evil"}`, `{"intent":"confirm","time":"2099-11-12 09:05"}`,
		`{"intent":"cancel","time":"2099-11-12 9:05"}`, `{"intent":"cancel","time":"2099-02-29 12:22"}`, `{"intent":"confirm"}`,
		strings.Replace(reminderExample, "self", "parent", 1), strings.Replace(reminderExample, "09:05", "09:04", 1), strings.Replace(reminderExample, "09:05", "09:05Z", 1), strings.Replace(reminderExample, "private-snack", " ", 1), strings.Replace(reminderExample, "private-snack", `hello\nthere`, 1), strings.Replace(reminderExample, "private-snack", strings.Repeat("a", 513), 1), strings.Replace(reminderExample, `"self",`, `"self","device":"bad",`, 1),
	} {
		if got := parseReminderPlan(raw, nil, now); got.action != "clarify" {
			t.Errorf("admitted %q as %s", raw, got.action)
		}
	}
	if parseReminderPlan(`{"intent":"confirm"}`, &reminderProposal{until: now}, now).action != "clarify" {
		t.Fatal("expired proposal")
	}
}

func TestReminderVoiceAuthorityAndSideEffects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		target := reminder.Target{Owner: "test", Device: "mac"}
		live := target
		allowed := true
		var duringRead func()
		store, err := reminder.Open(t.TempDir(), func() (reminder.Target, error) {
			if duringRead != nil {
				duringRead()
			}
			return live, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		v := voiceReminders{store, target, func() bool { return allowed }}
		ctx := context.Background()
		due := time.Now().Add(time.Hour)
		create := reminderPlan{action: "create", text: "private-test", due: due}
		cancel := reminderPlan{action: "cancel", due: due}
		test := func(plan reminderPlan, status string) *reminderProposal {
			t.Helper()
			out, p := v.apply(ctx, plan)
			if out["status"] != status {
				t.Fatalf("want %s got %v", status, out)
			}
			return p
		}
		confirm := func(p *reminderProposal) reminderPlan { return reminderPlan{action: "confirm", proposal: p} }
		test(cancel, "not_found")
		stale := test(create, "preview_create")
		time.Sleep(90 * time.Second)
		test(confirm(stale), "clarify")
		p := test(create, "preview_create")
		allowed = false
		test(confirm(p), "unverified")
		allowed = true
		session, stop := context.WithCancel(ctx)
		reads := 0
		duringRead = func() {
			reads++
			if reads == 2 {
				stop()
			}
		}
		out, _ := v.apply(session, confirm(p))
		duringRead = nil
		if out["status"] != "unverified" {
			t.Error("confirmed after session ended during binding lookup")
		}
		if rows, _ := store.List(target); len(rows) != 0 {
			t.Error("stale confirmation scheduled a reminder")
		}
		test(confirm(p), "scheduled")
		test(confirm(p), "scheduled")
		a := test(cancel, "preview_cancel")
		create.text = "private-other"
		b := test(create, "preview_create")
		test(confirm(b), "scheduled")
		test(cancel, "ambiguous")
		session, stop = context.WithCancel(ctx)
		reads = 0
		duringRead = func() {
			reads++
			if reads == 2 {
				stop()
			}
		}
		out, _ = v.apply(session, confirm(a))
		duringRead = nil
		if out["status"] != "unverified" {
			t.Error("canceled after session ended during binding lookup")
		}
		test(confirm(a), "canceled")
		rows, _ := store.List(target)
		if len(rows) != 2 || rows[0].Status != reminder.Canceled || rows[1].Status != reminder.Scheduled {
			t.Fatal("wrong cancellation or duplicate")
		}
		b = test(cancel, "preview_cancel")
		live = reminder.Target{}
		test(confirm(b), "unverified")
	})
}

func TestReminderVoiceListUpcoming(t *testing.T) {
	h, _ := voiceFixture(t, false)
	store, who := h.app.remindersFor(h.session.rec.owner)
	for i := range 4 {
		at := time.Now().Add(time.Duration(i+1) * time.Hour)
		if _, err := store.Schedule(who, reminder.Request{Key: fmt.Sprint(i), Recipient: "self", Text: fmt.Sprintf("private-%d", i), Zone: "Asia/Shanghai", Due: at}); err != nil {
			t.Fatal(err)
		}
	}
	// A bounded reply must still disclose how many items it omitted.
	h.planReminder("list", "private-list", `{"intent":"list"}`, "")
	ws, data := h.privateReply()
	items, _ := data["items"].([]any)
	if len(items) != 3 || data["total"] != float64(4) || object(items[0])["text"] != "private-0" || len(object(items[0])) != 4 {
		t.Errorf("unbounded or unsorted %v", data)
	}
	h.play(ws)
}

func TestReminderVoiceRevoke(t *testing.T) {
	h, a := voiceFixture(t, true)
	h.planReminder("request", "private-create", reminderExample, "")
	h.reminderResult("preview_create")
	h.ask("yes", "private-confirm")
	req, _ := h.nextRequest()
	s := h.session
	s.mu.Lock()
	p := s.lastInput
	retired := make(chan struct{})
	cancel := p.cancelIntent
	p.cancelIntent = func() { cancel(); close(retired) }
	s.mu.Unlock()
	a.unreadable.Store(true)
	h.returnReminder(req, `{"intent":"confirm"}`)
	select {
	case <-retired:
	case <-time.After(3 * time.Second):
		t.Fatal("classification did not retire")
	}
	s.mu.Lock()
	if s.output != nil && s.output.turn.ID == p.id {
		t.Error("revoked turn promoted")
	}
	s.mu.Unlock()
	a.unreadable.Store(false)
	if len(h.reminders()) != 0 {
		t.Fatal("unauthorized confirmation accepted")
	}
	h.noPrivateRecords()
}

func TestReminderVoiceCarryBeforePlayback(t *testing.T) {
	for _, extra := range []bool{false, true} {
		t.Run(fmt.Sprint(extra), func(t *testing.T) {
			h, _ := voiceFixture(t, false)
			h.planReminder("start", "private-start", reminderExample, "")
			ws, _ := h.privateReply()
			sendHomeworkAudio(t, ws, 1, true)
			id, n := h.readAudio("end")
			h.capture("a")
			s := h.session
			if err := s.receiveReceipt(map[string]any{"id": id, "accepted": n, "completed": n, "terminal": "played", "basis": "CoreAudio_dataPlayedBack"}); err != nil {
				t.Fatal(err)
			}
			text := "private-我确认创建这个提醒"
			if err := s.previewInput(map[string]any{"item_id": "a", "text": text}); err != nil {
				t.Fatal(err)
			}
			h.capture("b")
			h.final("a", text)
			if extra {
				if err := s.previewInput(map[string]any{"item_id": "b", "text": "这次"}); err != nil {
					t.Fatal(err)
				}
				h.capture("c")
				h.final("b", "")
				h.final("c", "")
			} else {
				h.final("b", "")
			}
			h.chooseReminder(text, `{"intent":"confirm"}`, "")
			h.reminderResult("clarify")
			if len(h.reminders()) != 0 {
				t.Fatal("carried pre-playback confirmation scheduled")
			}
			h.noPrivateRecords()
		})
	}
}

func TestReminderVoiceDeadlineWhileAuthorizing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		target := reminder.Target{Owner: "test", Device: "mac"}
		store, err := reminder.Open(t.TempDir(), func() (reminder.Target, error) { return target, nil })
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		var reads int
		v := voiceReminders{store, target, func() bool {
			reads++
			if reads == 2 {
				time.Sleep(10 * time.Millisecond)
			}
			return true
		}}
		now := time.Now()
		p := &reminderProposal{action: "create", until: now.Add(90 * time.Second), item: reminder.Item{Request: reminder.Request{Key: "near", Zone: "Asia/Shanghai", Due: now.Add(5 * time.Millisecond), Text: "private-near", Recipient: "self"}}}
		out, _ := v.apply(context.Background(), reminderPlan{action: "confirm", proposal: p})
		rows, err := store.List(target)
		if err != nil || out["status"] != "unverified" || len(rows) != 0 {
			t.Fatal("scheduled a past time after authority delay", out, err)
		}
	})
}

func TestReminderVoiceAvailability(t *testing.T) {
	h, auth := voiceFixture(t, true)
	s := h.session
	for _, step := range []struct{ ready, authorized, connected bool }{
		{true, true, true}, {false, true, true}, {true, false, true}, {true, true, false},
	} {
		s.mu.Lock()
		s.reminderReady = step.ready
		s.mu.Unlock()
		auth.unreadable.Store(!step.authorized)
		facts := s.sessionFacts()
		prompt, err := s.product.InstructionsFor(facts, realtimestate.ContextFor(nil), step.connected, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		want := step.ready && step.authorized && step.connected
		if strings.Contains(prompt, "本机一次性提醒") != want || strings.Contains(prompt, "不会由你到时主动提醒") == want {
			t.Errorf("wrong capability %v", step)
		}
	}
}

func homeworkReminderOffer(t *testing.T, tablet bool) (*homeworkSpeechClient, homework.Ref) {
	t.Helper()
	h, auth := voiceFixture(t, tablet)
	if tablet {
		h.scope, _ = auth.resolve()
	} else {
		_, h.scope = h.app.homeworkSession(h.request("GET", "/homework", ""))
	}
	h.waitStatus("empty")
	ref := h.submit(homeworkHint)
	h.play(h.speech())
	h.playback(homework.Played)
	h.planReminder("offer", "private-明天提醒我吃点心", reminderExample, "")
	return h, ref
}

func TestReminderVoiceHomeworkPreviewThenEmpty(t *testing.T) {
	for _, tablet := range []bool{false, true} {
		t.Run(fmt.Sprint(tablet), func(t *testing.T) {
			h, _ := homeworkReminderOffer(t, tablet)
			if _, data := h.privateReply(); data["status"] != "preview_create" {
				t.Fatal("expected a reminder offer before playback")
			}
			if got := h.statusFrames(); len(got) == 0 || got[len(got)-1] != "thinking" {
				t.Fatalf("expected pending offer: %v", got)
			}
			h.capture("noise")
			s := h.session
			if err := s.previewInput(map[string]any{"item_id": "noise", "text": "先别讲了"}); err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			interrupted := s.output == nil
			s.mu.Unlock()
			if !interrupted {
				t.Fatal("preview did not interrupt the offer")
			}
			h.final("noise", "")
			if got := strings.Join(h.statusFrames(), ","); got != "homework_idle" {
				t.Fatalf("interrupted reminder offer left status %q", got)
			}
			if len(h.reminders()) != 0 {
				t.Fatal("empty capture confirmed a reminder")
			}
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestReminderVoiceHomeworkWithdrawnDuringConfirmation(t *testing.T) {
	for _, tablet := range []bool{false, true} {
		t.Run(fmt.Sprint(tablet), func(t *testing.T) {
			h, ref := homeworkReminderOffer(t, tablet)
			h.reminderResult("preview_create", "private-snack")
			h.ask("accept", "private-确认")
			h.classify("private-确认", "ordinary")
			_, in := h.nextRequest()
			if in["pending"] != "create" {
				t.Fatal("confirmation did not reach the reminder selector")
			}
			// The same call stays open, but the request's original topic is gone.
			h.do(h.request("DELETE", "/homework", homeworkRef(ref)), 200)
			if got := strings.Join(h.statusFrames(), ","); got != "listening,thinking,homework_idle" {
				t.Fatalf("withdrawn confirmation left stale call status: %q", got)
			}
			h.waitStatus("empty")
			if len(h.reminders()) != 0 || len(h.requests) != 0 || len(h.calls) != 0 {
				t.Fatal("withdrawn confirmation scheduled a reminder or started a reply")
			}
			h.planReminder("again", "private-确认", `{"intent":"confirm"}`, "")
			h.reminderResult("clarify")
			if len(h.reminders()) != 0 {
				t.Fatal("confirmation outlived the withdrawn request")
			}
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

// A spoken homework correction is not permission to apply a previous reminder
// proposal. Conversely, discussing a reminder must not replace the revised task.
func TestReminderVoiceHomeworkRevision(t *testing.T) {
	for _, tablet := range []bool{false, true} {
		t.Run(fmt.Sprint(tablet), func(t *testing.T) {
			h, auth := voiceFixture(t, tablet)
			h.ws.SetReadDeadline(time.Now().Add(12 * time.Second))
			if tablet {
				h.scope, _ = auth.resolve()
			} else {
				_, h.scope = h.app.homeworkSession(h.request("GET", "/homework", ""))
			}
			h.waitStatus("empty")
			old := h.submit(homeworkHint)
			h.play(h.speech())
			h.playback(homework.Played)
			h.planReminder("offer", "private-明天提醒我吃点心", reminderExample, "")
			h.reminderResult("preview_create", "private-snack")
			panel := h.revision("correction", oralSix, homework.OralAnswer)
			job := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
			if job.ref.Version != old.Version+1 || panel["answer_source"] != "oral" || len(h.reminders()) != 0 {
				t.Fatal("oral answer accepted the reminder or failed to revise the current task")
			}
			updated := homeworkHint
			updated.Answer, updated.Verdict, updated.Hint = "6", "correct", "平均分对了"
			job.result <- updated
			h.play(h.speech())
			h.playback(homework.Played)
			h.planReminder("late", "private-我确认", `{"intent":"confirm"}`, "")
			h.reminderResult("clarify")
			if len(h.reminders()) != 0 {
				t.Fatal("stale approval persisted a reminder")
			}
			h.planReminder("new", "private-重新设提醒", reminderExample, "")
			h.reminderResult("preview_create", "private-snack")
			h.planReminder("approve", "private-我确认", `{"intent":"confirm"}`, "create")
			h.reminderResult("scheduled", "private-snack")
			h.ask("why", "private-刚才改成六为什么对")
			h.classify("private-刚才改成六为什么对", "explain")
			req, data := h.nextRequest()
			raw, _ := json.Marshal(data)
			if object(data["analysis"])["answer"] != "6" || strings.Contains(string(raw), "private-snack") {
				t.Fatal("lost revised answer or leaked reminder into explanation")
			}
			h.play(req.upstream)
			current := h.playback(homework.Played)
			if current.Ref != job.ref || current.Analysis != updated || len(h.calls) != 0 || len(h.reminders()) != 1 {
				t.Fatal("follow-up changed reminder or analyzed the photo again")
			}
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}
