package realtimelive

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"familyrobot/internal/homework"
	"github.com/gorilla/websocket"
)

type tabletAuthority struct {
	id         atomic.Value
	unreadable atomic.Bool
}

func (a *tabletAuthority) resolve() (homework.Scope, error) {
	if a.unreadable.Load() {
		return homework.Scope{}, errors.New("unavailable")
	}
	id, _ := a.id.Load().(string)
	if id == "" {
		return homework.Scope{}, nil
	}
	return homework.Scope{Owner: "wechat_tablet:home", Device: id}, nil
}

func tabletClients(t *testing.T) (*homeworkClient, *homeworkClient, *tabletAuthority) {
	a := new(tabletAuthority)
	a.id.Store(tabletFixtureID)
	mac := newHomeworkClients(t, a.resolve)
	mux := http.NewServeMux()
	mux.Handle("/tablet/live", mac.app.TabletHandler(func(string) bool { return true }))
	mux.Handle("/tablet/", mac.app.TabletHomeworkHandler())
	server := httptest.NewServer(mux)
	server.Client().Timeout = 5 * time.Second
	t.Cleanup(server.Close)
	return mac, &homeworkClient{t: t, app: mac.app, id: tabletFixtureID, server: server, tablet: true, photo: mac.photo}, a
}

func (c *homeworkClient) connectTablet(enabled bool) {
	t := c.t
	t.Helper()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(c.server.URL, "http")+"/tablet/live", http.Header{"X-Tablet-Id": {c.id}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	var ready map[string]any
	if err := ws.ReadJSON(&ready); err != nil || ready["type"] != "ready" || (ready["homework"] == true) != enabled {
		t.Fatalf("unexpected tablet ready %v %v", ready, err)
	}
	c.ready = ready
	c.sessionID = ready["session_id"].(string)
	c.ws = ws
}

func TestTabletHomeworkSession(t *testing.T) {
	mac, c, a := tabletClients(t)
	c.do(c.request("GET", "/homework", ""), 403)
	a.id.Store("")
	c.connectTablet(false)
	c.do(c.request("GET", "/homework", ""), 403)
	c.disconnect()
	a.id.Store(mac.id)
	c.id = mac.id
	c.connectTablet(false)
	c.do(c.request("GET", "/homework", ""), 403)
	c.disconnect()
	c.id = tabletFixtureID
	a.id.Store(c.id)
	c.connectTablet(true)
	c.waitStatus("empty")
	for _, key := range []string{"X-Tablet-ID", "X-Session-ID", "Authorization", "Origin", "Cookie", "X-Device-ID", "X-Family-ID", "X-Actor-ID", "X-URL"} {
		r := c.request("GET", "/homework", "")
		r.Header.Add(key, "external")
		c.do(r, 403)
	}
	stale := c.request("GET", "/homework", "")
	c.disconnect()
	c.connectTablet(true)
	c.do(stale, 403)
	mac.connect(true)
	r := c.request("GET", "/homework", "")
	r.Header.Set("X-Session-ID", mac.sessionID)
	c.do(r, 403)
	a.id.Store(mac.id)
	// Even if a trusted ID collides, reject the Mac lease before
	// parsing upload metadata or reading a body.
	r.Method = "POST"
	r.Header.Set("X-Tablet-ID", mac.id)
	c.do(r, 403)
	a.id.Store(c.id)
	c.waitStatus("empty")
	mac.waitStatus("empty")
}

func TestTabletHomeworkUploadAndIsolation(t *testing.T) {
	mac, c, a := tabletClients(t)
	macCalls, calls := mac.calls(), c.calls()
	mac.connect(true)
	c.connectTablet(true)
	c.waitStatus("empty")
	macRef := mac.do(mac.request("POST", "/homework", ""), 200)["ref"].(string)
	m := nextHomeworkCall(t, macCalls, hwFirst)
	release := c.holdHomeworkUpload(c.request("POST", "/homework", ""))
	mac.do(mac.request("POST", "/homework", ""), 429)
	a.id.Store("")
	if got := release(); got != 403 {
		t.Fatalf("revoked slow upload: %d", got)
	}
	a.id.Store(c.id)
	c.waitStatus("empty")
	ref := c.do(c.request("POST", "/homework", ""), 200)["ref"].(string)
	first := nextHomeworkCall(t, calls, hwFirst)
	c.do(c.request("DELETE", "/homework", macRef), 409)
	first.result <- homeworkHint
	if got := c.waitStatus("ready"); got["hint"] != homeworkHint.Hint {
		t.Fatal("no hint")
	}
	next := c.request("POST", "/homework", ref)
	next.Header.Set("X-Homework-Request", hwSecond)
	ref2 := c.do(next, 200)["ref"].(string)
	second := nextHomeworkCall(t, calls, hwSecond)
	c.do(c.request("POST", "/homework/cancel", ref), 409)
	if second.ctx.Err() != nil {
		t.Fatal("stale action canceled new version")
	}
	a.unreadable.Store(true)
	c.do(c.request("GET", "/homework", ""), 403)
	c.do(c.request("POST", "/homework/cancel", ref2), 403)
	a.unreadable.Store(false)
	if got := c.waitStatus("pending"); got["ref"] != ref2 {
		t.Fatal("lost pending")
	}
	c.do(c.request("POST", "/homework/cancel", ref2), 200)
	if second.ctx.Err() == nil {
		t.Fatal("did not cancel")
	}
	second.result <- homeworkHint
	c.waitStatus("canceled")
	c.do(c.request("DELETE", "/homework", ref2), 200)
	c.waitStatus("empty")
	if m.ctx.Err() != nil || mac.waitStatus("pending")["ref"] != macRef {
		t.Fatal("tablet changed Mac")
	}
	m.result <- homeworkHint
	mac.waitStatus("ready")
}

func TestTabletHomeworkRevokeAndRebind(t *testing.T) {
	_, c, a := tabletClients(t)
	calls := c.calls()
	c.connectTablet(true)
	c.waitStatus("empty")
	oldScope, _ := a.resolve()
	oldRef := c.do(c.request("POST", "/homework", ""), 200)["ref"].(string)
	old := nextHomeworkCall(t, calls, hwFirst)
	late := c.request("DELETE", "/homework", oldRef)
	c.disconnect()
	if old.ctx.Err() != nil {
		t.Fatal("disconnected job lost")
	}
	a.id.Store("dev_" + strings.Repeat("a", 32))
	select {
	case <-old.ctx.Done():
	case <-time.After(4 * time.Second):
		t.Fatal("disconnected revoke did not cancel")
	}
	c.id = a.id.Load().(string)
	c.connectTablet(true)
	c.waitStatus("empty")
	if _, err := c.service().store.Current(oldScope); !errors.Is(err, homework.ErrNotFound) {
		t.Fatal("old material retained", err)
	}
	newRef := c.do(c.request("POST", "/homework", ""), 200)["ref"]
	c.do(late, 403)
	old.result <- homeworkHint
	fresh := nextHomeworkCall(t, calls, hwFirst)
	if fresh.ctx.Err() != nil || newRef == oldRef || c.waitStatus("pending")["ref"] != newRef {
		t.Fatal("late actions touched new binding")
	}
	fresh.result <- homeworkHint
	c.waitStatus("ready")
}

func TestTabletHomeworkRestart(t *testing.T) {
	root := t.TempDir()
	a := new(tabletAuthority)
	a.id.Store(tabletFixtureID)
	scope, _ := a.resolve()
	cfg := Config{URL: "wss://dashscope.aliyuncs.com", Key: "test", TabletHomework: a.resolve}
	open := func() *Server {
		s := NewServer(cfg, nil, root, "test")
		if s.InitializationError() != nil {
			t.Fatal(s.InitializationError())
		}
		t.Cleanup(func() { s.CloseActive(t.Context()) })
		return s
	}
	s := open()
	if s.homework != nil {
		t.Fatal("tablet enabled Mac")
	}
	req := homework.Submission{TaskID: hwTask, RequestID: hwFirst, Photo: homeworkTestPhoto(t)}
	if _, _, err := s.tabletHomework.store.Accept(scope, req); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseActive(t.Context()); err != nil {
		t.Fatal(err)
	}
	a.unreadable.Store(true)
	s = open()
	if got, err := s.tabletHomework.store.Current(scope); err != nil || got.Status != homework.Unknown {
		t.Fatal("erased on authority failure", err)
	}
	if err := s.CloseActive(t.Context()); err != nil {
		t.Fatal(err)
	}
	a.unreadable.Store(false)
	a.id.Store("")
	s = open()
	if _, err := s.tabletHomework.store.Progress(scope); !errors.Is(err, homework.ErrNotFound) {
		t.Fatal("revoked task survived restart")
	}
	entries, err := os.ReadDir(filepath.Join(root, ".homework-tablet"))
	if err != nil || len(entries) != 1 || entries[0].Name() != ".lock" {
		t.Fatal("revoked files survived", entries, err)
	}
}

func TestTabletHomeworkSpeech(t *testing.T) {
	_, c, a := tabletClients(t)
	h := setupHomeworkSpeech(t, c, "C")
	c.connectTablet(true)
	h.session = c.app.activeHomeworkSession(c.id, c.sessionID)
	h.scope, _ = a.resolve()
	if h.session == nil || h.session.sessionFacts()["homework_enabled"] == true {
		t.Fatal("invalid pre-panel voice")
	}
	c.waitStatus("empty")
	facts := h.session.sessionFacts()
	if facts["homework_enabled"] != true || facts["homework_tablet"] != true {
		t.Fatal("tablet capability not bound")
	}
	h.ask("start", "检查这题")
	h.classify("检查这题", "select_photo")
	guide, _ := h.nextRequest()
	if text := guide.settings["instructions"].(string); !strings.Contains(text, "拍清") || !strings.Contains(text, "确认检查") || strings.Contains(text, "选好") {
		t.Fatal("expected tablet photo guidance")
	}
	h.play(guide.upstream)
	h.submit(homeworkHint)
	h.play(h.speech())
	h.playback(homework.Played)
	panel := h.revision("answer", oralSix, homework.OralAnswer)
	if panel["answer_source"] != "oral" {
		t.Fatal("lost oral source")
	}
	call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
	revised := homeworkHint
	revised.Answer, revised.Verdict = "6", "correct"
	call.result <- revised
	h.play(h.speech())
	h.playback(homework.Played)
	h.ask("why", "为什么")
	h.classify("为什么", "explain")
	req, data := h.nextRequest()
	if object(data["analysis"])["answer"] != "6" {
		t.Fatal("wrong revision")
	}
	rt := h.play(req.upstream)
	a.id.Store("")
	if rt.homeworkAllowed() || h.session.homeworkActive() {
		t.Fatal("revoked voice still active")
	}
	c.do(c.request("GET", "/homework", ""), 403)
	c.disconnect()
	h.noPrivateRecords()
}

// A failed authorization read can recover before the caller checks again.
// The stream itself must retire a begun reply on the first loss of access.
func TestTabletHomeworkTransientLoss(t *testing.T) {
	for _, tc := range []struct {
		name               string
		packets, denyCheck int
	}{
		{"before next packet", 2, 1}, {"at release", 2, 2}, {"before end", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, c, _ := tabletClients(t)
			h := setupHomeworkSpeech(t, c, "C")
			c.connectTablet(true)
			s := c.app.activeHomeworkSession(c.id, c.sessionID)
			h.session = s
			rt := s.addTurn()
			checks := 0
			s.mu.Lock()
			rt.homeworkAllowed = func() bool {
				if rt.turn.Sent == 1440 {
					checks++
					return checks != tc.denyCheck
				}
				return true
			}
			s.mu.Unlock()
			s.streamReply(rt, musicRoute{}, nil, func(_ context.Context, emit func(string, []byte) error) error {
				return emit("audio", make([]byte, tc.packets*2880))
			})
			close(rt.done)
			s.mu.Lock()
			drained := rt.turn.Cut && rt.turn.DrainTarget != nil && *rt.turn.DrainTarget == 1440 && s.output == nil && !rt.turn.Ended
			s.mu.Unlock()
			if !drained {
				t.Fatal("one failed check left playback without a drain")
			}
			id, n := h.readAudio("drain")
			if n != 1440 {
				t.Fatal("sent audio after access loss")
			}
			if err := s.receiveReceipt(map[string]any{"id": id, "accepted": n, "completed": n, "terminal": "drained", "basis": "wechat_audio_ended"}); err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if rt.homeworkPlayed || !s.homeworkIdleLocked() {
				t.Fatal("drained reply counted as played or blocked next turn")
			}
		})
	}
}

func TestTabletHomeworkPhotoIdentity(t *testing.T) {
	_, c, a := tabletClients(t)
	h := setupHomeworkSpeech(t, c, "C")
	c.connectTablet(true)
	h.session = c.app.activeHomeworkSession(c.id, c.sessionID)
	h.scope, _ = a.resolve()
	c.waitStatus("empty")
	first := c.do(c.request("POST", "/homework", ""), 200)
	call := nextHomeworkCall(t, h.calls, hwFirst)
	if first["photo_id"] != call.ref.Token {
		t.Fatal("uploaded photo has no stable identity")
	}
	call.result <- homeworkHint
	h.play(h.speech())
	h.playback(homework.Played)
	panel := h.revision("again", "按原图重算一遍", homework.Recalculate)
	again := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
	if panel["photo_id"] != first["photo_id"] || panel["ref"] == first["ref"] {
		t.Fatal("photo-only revision lost its original image")
	}
	again.result <- homeworkHint
	h.play(h.speech())
	h.playback(homework.Played)
	if h.waitStatus(homework.Ready)["photo_id"] != first["photo_id"] {
		t.Fatal("completed revision lost its original image")
	}
	req := c.request("POST", "/homework", panel["ref"].(string))
	req.Header.Set("X-Homework-Request", hwSecond)
	fresh := c.do(req, 200)
	upload := nextHomeworkCall(t, h.calls, hwSecond)
	if fresh["photo_id"] == first["photo_id"] || fresh["photo_id"] != upload.ref.Token {
		t.Fatal("same task upload retained old image identity")
	}
	upload.result <- homeworkHint
	h.play(h.speech())
	h.playback(homework.Played)
	h.disconnect()
	h.noPrivateRecords()
}
