package realtimelive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"familyrobot/internal/homework"
	"familyrobot/internal/recordstore"
	"familyrobot/internal/voiceidentity"
	"github.com/gorilla/websocket"
)

func TestHomeworkDeviceRegistration(t *testing.T) {
	root := t.TempDir()
	registry, err := voiceidentity.Open(filepath.Join(root, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixture, _, err := registry.Enroll("mac_fixture")
	if err != nil {
		t.Fatal(err)
	}
	for _, device := range []string{"legacy_unattributed", "dev_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", fixture.ID} {
		cfg := Config{URL: "wss://dashscope.aliyuncs.com", Key: "synthetic"}
		cfg.HomeworkDevice = device
		s := NewServer(cfg, nil, root, "test")
		if s.InitializationError() == nil {
			t.Error("enabled homework for unregistered or non-native Mac")
		}
		s.CloseActive(t.Context())
	}
	native, _, err := registry.Enroll("mac_native")
	if err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []Config{
		{HomeworkDevice: native.ID, URL: "wss://foo.invalid", Key: "synthetic"},
		{HomeworkDevice: native.ID, URL: "wss://dashscope.aliyuncs.com", Key: "synthetic", MemoryOnly: true},
	} {
		s := NewServer(cfg, nil, root, "test")
		if s.InitializationError() == nil {
			t.Error("unsafe configuration admitted")
		}
		s.CloseActive(t.Context())
	}
	off := NewServer(Config{}, nil, root, "test")
	defer off.CloseActive(t.Context())
	if off.InitializationError() != nil {
		t.Fatal("disabled homework affected startup")
	}
	w := httptest.NewRecorder()
	off.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/homework", nil))
	if w.Code != 404 {
		t.Error("disabled route exposed")
	}
	if _, err := os.Stat(filepath.Join(root, ".homework")); !os.IsNotExist(err) {
		t.Error("disabled or rejected config created storage")
	}
}

type homeworkClient struct {
	t                  *testing.T
	app                *Server
	server             *httptest.Server
	id, key, sessionID string
	ws                 *websocket.Conn
	photo              []byte
	tablet             bool
	ready              map[string]any
}

func newHomeworkClient(t *testing.T) *homeworkClient {
	return newHomeworkClients(t, nil)
}

func newHomeworkClients(t *testing.T, resolve func() (homework.Scope, error)) *homeworkClient {
	t.Helper()
	root := t.TempDir()
	registry, err := voiceidentity.Open(filepath.Join(root, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	device, key, err := registry.Enroll("mac_native")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{URL: "wss://dashscope.aliyuncs.com", Key: "synthetic", Synthetic: true}
	cfg.HomeworkDevice = device.ID
	cfg.TabletHomework = resolve
	if resolve != nil {
		cfg.MaxSessions = 3
	}
	app := NewServer(cfg, nil, root, "test")
	if err := app.InitializationError(); err != nil {
		t.Fatal(err)
	}
	// Exercise the actual Mac WebSocket and session startup without dialing a provider.
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		c.WriteJSON(map[string]string{"type": "session.created"})
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
			c.WriteJSON(map[string]any{"type": "session.updated", "session": map[string]bool{"enable_search": false}})
		}
	}))
	app.cfg.URL = "ws" + strings.TrimPrefix(provider.URL, "http")
	server := httptest.NewServer(app.Handler())
	server.Client().Timeout = 4 * time.Second
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := app.CloseActive(ctx); err != nil {
			t.Error(err)
		}
		server.Close()
		provider.Close()
	})
	return &homeworkClient{t: t, app: app, server: server, id: device.ID, key: key, photo: homeworkTestPhoto(t)}
}

func homeworkTestPhoto(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 64, 64))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func (c *homeworkClient) connect(enabled bool) {
	t := c.t
	t.Helper()
	var body string
	if c.id != "" {
		body = `{"device_id":"` + c.id + `"}`
	}
	token := ownedRequest(t, c.server.URL, "/pair", body, c.key, 200)["ticket"].(string)
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(c.server.URL, "http")+"/live", http.Header{"Authorization": {"Bearer " + token}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	var ready map[string]any
	if err := ws.ReadJSON(&ready); err != nil || ready["type"] != "ready" {
		t.Fatalf("no ready: %v", err)
	}
	if flag, has := ready["homework"]; has != enabled || (enabled && flag != true) {
		t.Fatalf("homework capability: %v want %t", flag, enabled)
	}
	c.ready = ready
	c.sessionID = ready["session_id"].(string)
	c.ws = ws
}

func (c *homeworkClient) disconnect() {
	c.t.Helper()
	done := singleActiveDone(c.app)
	c.ws.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		c.t.Fatal("session did not release the lease")
	}
}

const (
	hwTask   = "c3bd0b43-e6ff-4b11-9b88-000000000001"
	hwFirst  = "c3bd0b43-e6ff-4b11-9b88-000000000002"
	hwSecond = "c3bd0b43-e6ff-4b11-9b88-000000000003"
)

func (c *homeworkClient) request(method, path, base string) *http.Request {
	c.t.Helper()
	var body io.Reader
	if method == "POST" && path == "/homework" {
		body = bytes.NewReader(c.photo)
	}
	r, err := http.NewRequest(method, c.server.URL+path, body)
	if err != nil {
		c.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+c.key)
	r.Header.Set("X-Device-ID", c.id)
	if c.tablet {
		r.URL.Path = "/tablet" + path
		r.Header.Del("Authorization")
		r.Header.Del("X-Device-ID")
		r.Header.Set("X-Tablet-ID", c.id)
	}
	r.Header.Set("X-Session-ID", c.sessionID)
	if body != nil {
		r.Header.Set("Content-Type", "image/png")
		r.Header.Set("X-Homework-Task", hwTask)
		r.Header.Set("X-Homework-Request", hwFirst)
	}
	if base != "" {
		r.Header.Set("X-Homework-Base", base)
	}
	return r
}

func (c *homeworkClient) do(r *http.Request, want int) map[string]any {
	t := c.t
	t.Helper()
	resp, err := c.server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != want || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%s %s status=%d want %d, cache=%q err=%v", r.Method, r.URL.Path, resp.StatusCode, want, resp.Header.Get("Cache-Control"), err)
	}
	if want >= 400 {
		if len(raw) > 0 {
			t.Error("unexpected error details")
		}
		return nil
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		t.Fatal("invalid JSON response")
	}
	for k := range data {
		switch k {
		case "status", "task_id", "request_id", "version", "ref", "photo_id", "hint", "verdict", "clarification", "answer_source", "oral_condition", "voice_retry":
		default:
			t.Errorf("unexpected response field %s", k)
		}
	}
	return data
}

func TestHomeworkMacSession(t *testing.T) {
	c := newHomeworkClient(t)
	c.do(c.request("GET", "/homework", ""), 403)
	c.connect(true)
	if got := c.do(c.request("GET", "/homework", ""), 200); len(got) != 1 || got["status"] != "empty" {
		t.Error("expected empty")
	}
	for header, value := range map[string]string{"Origin": "", "X-Device-ID": "unknown", "X-Session-ID": "old", "Authorization": "Bearer " + strings.Repeat("a", 43)} {
		r := c.request("GET", "/homework", "")
		r.Header.Set(header, value)
		c.do(r, 403)
	}
	for _, header := range []string{"Authorization", "X-Device-ID", "X-Session-ID"} {
		r := c.request("GET", "/homework", "")
		r.Header.Add(header, "duplicate")
		c.do(r, 403)
	}
	w := httptest.NewRecorder()
	c.app.DeviceHandler(DeviceConfig{}).ServeHTTP(w, c.request("GET", "/homework", ""))
	if w.Code != 404 {
		t.Error("homework available on public device handler")
	}
	c.do(c.request("GET", "/homework?", ""), 400)
	c.do(c.request("GET", "/homework?x=1", ""), 400)
	c.do(c.request("HEAD", "/homework", ""), 405)
	stale := c.request("GET", "/homework", "")
	c.disconnect()
	c.connect(true)
	c.do(stale, 403)
	c.app.mu.Lock()
	c.app.leases[c.id].revoked = true
	c.app.mu.Unlock()
	c.do(c.request("GET", "/homework", ""), 403)
	c.disconnect()
	for _, kind := range []string{"mac_native", "mac_fixture", ""} {
		c.id, c.key = "", ""
		if kind != "" {
			other, key, err := c.app.devices.Enroll(kind)
			if err != nil {
				t.Fatal(err)
			}
			c.id, c.key = other.ID, key
		}
		c.connect(false)
		c.do(c.request("GET", "/homework", ""), 403)
		c.disconnect()
	}
}

type homeworkCall struct {
	ctx    context.Context
	ref    homework.Ref
	result chan homework.Analysis
}

func (c *homeworkClient) service() *homeworkService {
	if c.tablet {
		return c.app.tabletHomework
	}
	return c.app.homework
}

func (c *homeworkClient) calls() <-chan homeworkCall {
	calls := make(chan homeworkCall, 8)
	stop := make(chan struct{})
	c.t.Cleanup(func() { close(stop) })
	c.service().analyze = func(ctx context.Context, s *homework.Store, scope homework.Scope, ref homework.Ref) (homework.Analysis, error) {
		if _, ok := ctx.Deadline(); !ok {
			c.t.Error("analysis without deadline")
		}
		if jpg, err := s.Photo(scope, ref); err != nil || http.DetectContentType(jpg) != "image/jpeg" {
			c.t.Error("analysis started before durable JPEG")
		}
		call := homeworkCall{ctx: ctx, ref: ref, result: make(chan homework.Analysis, 1)}
		calls <- call
		// Deliberately deliver old results even after cancellation.
		select {
		case a := <-call.result:
			return a, nil
		case <-stop:
			return homework.Analysis{}, context.Canceled
		}
	}
	return calls
}

func nextHomeworkCall(t *testing.T, calls <-chan homeworkCall, request string) homeworkCall {
	t.Helper()
	select {
	case call := <-calls:
		if call.ref.RequestID != request {
			t.Fatalf("unexpected analysis request %q", call.ref.RequestID)
		}
		return call
	case <-time.After(3 * time.Second):
		t.Fatal("missing analysis call")
		return homeworkCall{}
	}
}

func (c *homeworkClient) waitStatus(status string) map[string]any {
	c.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		result := c.do(c.request("GET", "/homework", ""), 200)
		if result["status"] == status {
			return result
		}
		if result["status"] != "pending" || time.Now().After(deadline) {
			c.t.Fatalf("got %v want %s", result["status"], status)
		}
	}
}

func TestHomeworkUploadLifecycle(t *testing.T) {
	c := newHomeworkClient(t)
	calls := c.calls()
	c.connect(true)
	first := c.do(c.request("POST", "/homework", ""), 200)
	ref := first["ref"].(string)
	if first["status"] != "pending" || first["version"] != 1.0 || first["task_id"] != hwTask || first["request_id"] != hwFirst || len(ref) == 0 || len(ref) > 2048 {
		t.Fatal("missing first task metadata")
	}
	a := nextHomeworkCall(t, calls, hwFirst)
	if first["photo_id"] != a.ref.Token {
		t.Error("missing uploaded photo identity")
	}
	if dup := c.do(c.request("POST", "/homework", ""), 200); dup["ref"] != ref || a.ctx.Err() != nil {
		t.Fatal("duplicate replaced task")
	}
	update := func(base string) *http.Request {
		r := c.request("POST", "/homework", base)
		r.Header.Set("X-Homework-Request", hwSecond)
		return r
	}
	c.do(update(""), 409)
	c.do(update("canceled_"+ref), 409)
	c.do(c.request("POST", "/homework", ref), 409)
	second := c.do(update(ref), 200)
	ref2 := second["ref"].(string)
	if ref2 == ref || second["version"] != 2.0 || second["request_id"] != hwSecond || a.ctx.Err() == nil {
		t.Fatal("replacement did not retire first job")
	}
	a.result <- homework.Analysis{Verdict: homework.VerdictInsufficient, Reason: "private", Clarification: "old"}
	b := nextHomeworkCall(t, calls, hwSecond)
	if second["photo_id"] == first["photo_id"] || second["photo_id"] != b.ref.Token {
		t.Error("replacement upload did not rotate photo identity")
	}
	for _, base := range []string{"", ref, "bogus"} {
		c.do(c.request("DELETE", "/homework", base), 409)
		c.do(c.request("POST", "/homework/cancel", base), 409)
	}
	if state := c.do(update(ref), 200); state["ref"] != ref2 || state["status"] != "pending" || b.ctx.Err() != nil {
		t.Fatal("old action or duplicate affected new job")
	}
	c.disconnect()
	if b.ctx.Err() != nil {
		t.Fatal("accepted work canceled by disconnect")
	}
	b.result <- homework.Analysis{Problem: "private", Answer: "private", KeyFacts: "private", Reason: "private", Verdict: "correct", Hint: "nice"}
	c.connect(true)
	got := c.waitStatus("ready")
	if got["verdict"] != "correct" || got["hint"] != "nice" || got["ref"] != ref2 || got["photo_id"] != b.ref.Token {
		t.Fatal("missing saved analysis")
	}
	if dup := c.do(update(ref), 200); dup["status"] != "ready" {
		t.Fatal("duplicate lost completed result")
	}
	if state := c.do(c.request("POST", "/homework/cancel", ref2), 200); state["status"] != "canceled" || len(state) != 5 {
		t.Fatal("canceled result exposed")
	}
	if state := c.do(c.request("DELETE", "/homework", ref2), 200); state["status"] != "empty" {
		t.Fatal("delete failed")
	}
	c.waitStatus("empty")
	select {
	case <-calls:
		t.Fatal("unrequested analysis")
	default:
	}
}

func TestHomeworkCanceledAndShutdown(t *testing.T) {
	c := newHomeworkClient(t)
	calls := c.calls()
	c.connect(true)
	ref := c.do(c.request("POST", "/homework", ""), 200)["ref"].(string)
	a := nextHomeworkCall(t, calls, hwFirst)
	c.do(c.request("POST", "/homework/cancel", ref), 200)
	if a.ctx.Err() == nil {
		t.Fatal("provider context not canceled")
	}
	a.result <- homework.Analysis{Verdict: "insufficient", Reason: "private", Clarification: "old"}
	// The selection predates cancellation, but starts uploading only
	// after the stop returned. The in-flight upload guard cannot see it.
	for _, id := range []string{hwTask, hwSecond} {
		stale := c.request("POST", "/homework", ref)
		stale.Header.Set("X-Homework-Task", id)
		stale.Header.Set("X-Homework-Request", hwSecond)
		c.do(stale, 409)
	}
	// A selection made after observing cancellation can proceed.
	r := c.request("POST", "/homework", "canceled_"+ref)
	r.Header.Set("X-Homework-Task", hwSecond)
	r.Header.Set("X-Homework-Request", hwSecond)
	c.do(r, 200)
	b := nextHomeworkCall(t, calls, hwSecond)
	// The acknowledgment is part of replay identity, not a permission
	// that can be added to or removed from an existing request.
	for _, base := range []string{"canceled_" + ref, ref} {
		replay := c.request("POST", "/homework", base)
		replay.Header.Set("X-Homework-Task", hwSecond)
		replay.Header.Set("X-Homework-Request", hwSecond)
		if base == ref {
			c.do(replay, 409)
		} else {
			c.do(replay, 200)
		}
	}
	done := make(chan error, 1)
	go func() { done <- c.app.CloseActive(t.Context()) }()
	select {
	case <-b.ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown did not cancel job")
	}
	b.result <- homework.Analysis{Verdict: "insufficient", Reason: "private", Clarification: "late"}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if store, err := homework.Open(filepath.Join(c.app.root, ".homework")); err != nil {
		t.Fatal("storage not released", err)
	} else {
		store.Close()
	}
}

func TestHomeworkImageLimits(t *testing.T) {
	c := newHomeworkClient(t)
	calls := c.calls()
	c.connect(true)
	for header, value := range map[string]string{"X-Homework-Task": strings.ToUpper(hwTask), "X-Homework-Request": "invalid"} {
		r := c.request("POST", "/homework", "")
		r.Header.Set(header, value)
		c.do(r, 400)
	}
	r := c.request("POST", "/homework", "")
	r.Header.Set("Content-Type", "image/jpeg")
	c.do(r, 415)
	pngPhoto := c.photo
	c.photo = nil
	c.do(c.request("POST", "/homework", ""), 400)
	c.photo = pngPhoto[:16]
	c.do(c.request("POST", "/homework", ""), 400)
	c.photo = make([]byte, (8<<20)+1)
	c.do(c.request("POST", "/homework", ""), 413)
	r = c.request("POST", "/homework", "")
	r.ContentLength = -1
	c.do(r, 413)
	ownedRequest(t, c.server.URL, "/devices", `{"client_type":"mac_native"}`+strings.Repeat(" ", 8192), "", 400)
	select {
	case <-calls:
		t.Fatal("bad photo triggered provider")
	default:
	}
	c.photo = pngPhoto
	c.do(c.request("POST", "/homework", ""), 200)
	a := nextHomeworkCall(t, calls, hwFirst)
	a.result <- homework.Analysis{Verdict: "insufficient", Reason: "private", Clarification: "retake the number"}
	if got := c.waitStatus("retake"); got["clarification"] != "retake the number" || got["verdict"] != "insufficient" {
		t.Fatal("retake missing")
	}
}

func TestHomeworkSlowUpload(t *testing.T) {
	t.Run("revoked", func(t *testing.T) { slowHomeworkUpload(t, true) })
	t.Run("reconnected", func(t *testing.T) { slowHomeworkUpload(t, false) })
}

func slowHomeworkUpload(t *testing.T, revoke bool) {
	c := newHomeworkClient(t)
	calls := c.calls()
	c.connect(true)

	release := c.holdHomeworkUpload(c.request("POST", "/homework", ""))
	c.waitStatus("empty")
	if revoke {
		// A revoked lease is invalid even before the socket is closed and
		// its context canceled.
		c.app.mu.Lock()
		c.app.leases[c.id].revoked = true
		c.app.mu.Unlock()
	} else {
		c.disconnect()
		c.connect(true)
	}
	if status := release(); status != 403 {
		t.Fatalf("slow upload status %d", status)
	}
	if revoke {
		c.disconnect()
		c.connect(true)
	}
	c.waitStatus("empty")
	select {
	case <-calls:
		t.Fatal("stale session triggered analysis")
	default:
	}
}

func TestHomeworkDeletePending(t *testing.T) {
	c := newHomeworkClient(t)
	calls := c.calls()
	c.connect(true)
	ref := c.do(c.request("POST", "/homework", ""), 200)["ref"].(string)
	call := nextHomeworkCall(t, calls, hwFirst)
	c.do(c.request("DELETE", "/homework", ref), 200)
	if call.ctx.Err() == nil {
		t.Error("deleted job still running")
	}
	call.result <- homework.Analysis{Verdict: "insufficient", Reason: "private", Clarification: "old"}
	// Same client IDs after a clear represent a new task, with a new token.
	next := c.do(c.request("POST", "/homework", ""), 200)
	if next["ref"] == ref || next["version"] != 1.0 {
		t.Error("reused deleted reference")
	}
	fresh := nextHomeworkCall(t, calls, hwFirst)
	c.do(c.request("DELETE", "/homework", ref), 409)
	if got := c.do(c.request("GET", "/homework", ""), 200); got["status"] != "pending" || got["ref"] != next["ref"] {
		t.Fatal("deleted result attached to new task")
	}
	fresh.result <- homework.Analysis{}
	c.waitStatus("failed")
}

func TestHomeworkProviderFailure(t *testing.T) {
	for status, failure := range map[string]error{"unknown": context.DeadlineExceeded, "failed": errors.New("private provider response")} {
		t.Run(status, func(t *testing.T) {
			c := newHomeworkClient(t)
			c.app.homework.analyze = func(context.Context, *homework.Store, homework.Scope, homework.Ref) (homework.Analysis, error) {
				return homework.Analysis{}, failure
			}
			c.connect(true)
			first := c.do(c.request("POST", "/homework", ""), 200)
			if got := c.waitStatus(status); len(got) != 6 || got["photo_id"] != first["photo_id"] {
				t.Error("provider failure lost photo identity or exposed unexpected details")
			}
		})
	}
}

func (c *homeworkClient) holdHomeworkUpload(upload *http.Request) func() int {
	t := c.t
	t.Helper()
	// 100 Continue is generated by net/http on the first body read. Hold
	// the reader there while the test changes the lease or the task.
	reading := make(chan struct{}, 1)
	trace := &httptrace.ClientTrace{Got100Continue: func() { reading <- struct{}{} }}
	start := func(r *http.Request) *http.Request {
		r.Header.Set("Expect", "100-continue")
		return r.WithContext(httptrace.WithClientTrace(r.Context(), trace))
	}
	denied := start(c.request("POST", "/homework", ""))
	denied.Header.Del("Authorization")
	if c.tablet {
		denied.Header.Del("X-Tablet-ID")
	}
	c.do(denied, 403)
	select {
	case <-reading:
		t.Fatal("read before authentication")
	default:
	}
	upload = start(upload)
	reader, writer := io.Pipe()
	t.Cleanup(func() { writer.Close() })
	upload.Body = reader
	finished := make(chan int, 1)
	go func() {
		resp, err := c.server.Client().Do(upload)
		if err != nil {
			finished <- 0
			return
		}
		resp.Body.Close()
		finished <- resp.StatusCode
	}()
	select {
	case <-reading:
	case <-time.After(3 * time.Second):
		t.Fatal("authenticated upload not reading")
	}
	c.do(start(c.request("POST", "/homework", "")), 429)
	select {
	case <-reading:
		t.Fatal("read second body while busy")
	default:
	}

	return func() int {
		if _, err := writer.Write(c.photo); err != nil {
			t.Fatal(err)
		}
		writer.Close()
		return <-finished
	}
}

func TestHomeworkStopDuringUpload(t *testing.T) {
	for _, action := range []string{"delete", "cancel"} {
		t.Run(action, func(t *testing.T) {
			c := newHomeworkClient(t)
			calls := c.calls()
			c.connect(true)
			ref := c.do(c.request("POST", "/homework", ""), 200)["ref"].(string)
			first := nextHomeworkCall(t, calls, hwFirst)
			first.result <- homework.Analysis{}
			c.waitStatus("failed")
			upload := c.request("POST", "/homework", "")
			if action == "cancel" {
				upload.Header.Set("X-Homework-Base", ref)
				upload.Header.Set("X-Homework-Request", hwSecond)
			}
			release := c.holdHomeworkUpload(upload)
			if action == "delete" {
				c.do(c.request("DELETE", "/homework", ref), 200)
			} else {
				c.do(c.request("POST", "/homework/cancel", ref), 200)
			}
			if got := release(); got != 409 {
				t.Fatalf("upload revived stopped task: status %d", got)
			}
			if action == "cancel" {
				c.waitStatus("canceled")
				c.do(c.request("DELETE", "/homework", ref), 200)
			}
			c.waitStatus("empty")
			select {
			case <-calls:
				t.Fatal("old upload restarted analysis")
			default:
			}
			// Reusing the identifiers is allowed in a new request after deletion.
			newRef := c.do(c.request("POST", "/homework", ""), 200)["ref"]
			if newRef == ref {
				t.Fatal("new request retired with inflight retry")
			}
			nextHomeworkCall(t, calls, hwFirst).result <- homework.Analysis{}
		})
	}
}

func TestHomeworkMissingPhoto(t *testing.T) {
	for _, action := range []string{"clear", "replace"} {
		t.Run(action, func(t *testing.T) {
			c := newHomeworkClient(t)
			calls := c.calls()
			c.connect(true)
			ref := c.do(c.request("POST", "/homework", ""), 200)["ref"].(string)
			nextHomeworkCall(t, calls, hwFirst).result <- homework.Analysis{
				Verdict: "insufficient", Reason: "private", Clarification: "previous photo only",
			}
			c.waitStatus("retake")
			stale := c.request("GET", "/homework", "")
			c.disconnect()
			files, err := filepath.Glob(filepath.Join(c.app.root, ".homework", "*.jpg"))
			if err != nil || len(files) != 1 {
				t.Fatal("expected stored photo")
			}
			if err := os.Remove(files[0]); err != nil {
				t.Fatal(err)
			}
			c.connect(true)
			c.do(stale, 403)
			lost := c.do(c.request("GET", "/homework", ""), 200)
			if lost["status"] != "failed" || lost["ref"] != ref || len(lost) != 5 || lost["photo_id"] != nil {
				t.Fatal("missing photo must expose only a failed status and its recovery reference")
			}
			ref = lost["ref"].(string)
			bad := homeworkRef(homework.Ref{Token: "wrong"})
			c.do(c.request("DELETE", "/homework", bad), 409)
			if action == "clear" {
				c.do(c.request("DELETE", "/homework", ref), 200)
				c.waitStatus("empty")
				return
			}
			r := c.request("POST", "/homework", ref)
			r.Header.Set("X-Homework-Request", hwSecond)
			if got := c.do(r, 200); got["version"] != 2.0 {
				t.Fatal("did not replace missing photo")
			}
			nextHomeworkCall(t, calls, hwSecond).result <- homework.Analysis{}
		})
	}
}

func TestHomeworkDisabledCleanup(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".homework")
	store, err := homework.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var photo bytes.Buffer
	if err := png.Encode(&photo, image.NewGray(image.Rect(0, 0, 16, 16))); err != nil {
		t.Fatal(err)
	}
	_, _, err = store.Accept(homework.Scope{Owner: "owner", Device: "device"}, homework.Submission{TaskID: hwTask, RequestID: hwFirst, Photo: photo.Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatal("missing snapshot")
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var snapshot recordstore.Snapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.UpdatedAt = time.Now().Add(-8 * 24 * time.Hour)
	data, err = json.Marshal(snapshot)
	if err != nil || os.WriteFile(files[0], data, 0600) != nil {
		t.Fatal("aging failed")
	}
	app := NewServer(Config{}, nil, root, "test")
	defer app.CloseActive(t.Context())
	if app.InitializationError() != nil {
		t.Fatal("cleanup prevented voice startup")
	}
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/homework", nil))
	if w.Code != 404 {
		t.Error("cleanup enabled homework route")
	}
	for _, pattern := range []string{"*.jpg", "*.json"} {
		if matches, err := filepath.Glob(filepath.Join(dir, pattern)); err != nil || len(matches) != 0 {
			t.Error("disabled service retained expired", pattern)
		}
	}
	if other, err := homework.Open(dir); err == nil {
		other.Close()
		t.Fatal("no ongoing retention worker")
	}
}

func TestHomeworkDisabledUnsafeDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".homework")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	app := NewServer(Config{}, nil, root, "test")
	defer app.CloseActive(t.Context())
	if app.InitializationError() != nil {
		t.Fatal("unsafe historical directory prevented voice startup")
	}
	if _, err := os.Stat(filepath.Join(dir, ".lock")); !os.IsNotExist(err) {
		t.Fatal("touched non-private history")
	}
}
