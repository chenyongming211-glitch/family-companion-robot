package management

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const reminderRoute = "/api/tablet/reminders"

func TestTabletReminderGateway(t *testing.T) {
	for _, path := range []string{reminderRoute + "/audio", reminderRoute + "/claim", "/api/tablet/live"} {
		wait := tabletTransport("", path).ResponseHeaderTimeout
		if path == reminderRoute+"/audio" {
			if wait <= 10*time.Second || wait >= 15*time.Second {
				t.Fatal("audio deadline outside synthesis and public writer deadlines", wait)
			}
		} else if wait != 5*time.Second {
			t.Fatal("changed non-audio deadline")
		}
	}
	s, _ := tabletFixture(t)
	id, credential := bindTablet(t, s, login(t, s, "family", "alice"))
	ticket := issueTicket(t, s, credential)
	var calls atomic.Int32
	s.opts.MemoryControlSocket = memoryTestListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-Tablet-ID") != id || r.Host != "voice-control" || r.ContentLength != 0 {
			t.Error("wrong private identity")
		}
		for _, key := range []string{"Authorization", "Cookie", "X-Session-ID", "X-Device-ID", "X-Homework-Task"} {
			if r.Header.Get(key) != "" {
				t.Error("leaked header", key)
			}
		}
		switch r.RequestURI {
		case "/tablet/reminders":
			if r.Method != "GET" {
				t.Error("list method")
			}
			io.WriteString(w, `{"items":[]}`)
			return
		case "/tablet/reminders/receipt":
			if r.Header.Get("X-Reminder-Delivery") != studySession || r.Header.Get("X-Reminder-Receipt") != "played" {
				t.Error("incorrect receipt")
			}
		case "/tablet/reminders/audio":
			if r.Header.Get("X-Reminder-ID") != studySession || r.Header.Get("X-Reminder-Delivery") != studySession || r.Header.Get("X-Reminder-Receipt") != "" {
				t.Error("wrong audio scope")
			}
		case "/tablet/reminders/cancel":
			if r.Header.Get("X-Reminder-ID") != studySession {
				t.Error("missing ID")
			}
		case "/tablet/reminders/claim":
			if r.Header.Get("X-Reminder-ID") != "" {
				t.Error("forwarded untrusted claim id")
			}
		default:
			t.Error("incorrect private route")
		}
		if r.Method != "POST" {
			t.Error("mutation method")
		}
		io.WriteString(w, `{"status":"done"}`)
	}))
	send := func(method, suffix, auth string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, "http://localhost"+reminderRoute+suffix, nil)
		req.Header.Set("Authorization", "Bearer "+auth)
		for _, k := range []string{"X-Tablet-ID", "X-Device-ID", "X-Homework-Task", "Cookie"} {
			req.Header.Set(k, "untrusted")
		}
		req.Header.Set("X-Reminder-ID", studySession)
		req.Header.Set("X-Reminder-Delivery", studySession)
		req.Header.Set("X-Reminder-Receipt", "played")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("gateway %s %s status=%d want %d", method, suffix, w.Code, want)
		}
	}
	send("GET", "", ticket, 401)
	send("GET", "/claim", ticket, 401)
	send("GET", "?other=x", credential, 400)
	send("POST", "", credential, 405)
	send("GET", "/claim", credential, 405)
	send("GET", "/audio", credential, 405)
	send("POST", "/audio", ticket, 401)
	send("GET", "", credential, 200)
	for _, suffix := range []string{"/claim", "/cancel", "/receipt", "/audio"} {
		send("POST", suffix, credential, 200)
	}
	for _, name := range []string{"body", "duplicate", "missing", "wrong receipt", "unknown id"} {
		req := httptest.NewRequest("POST", reminderRoute+"/receipt", nil)
		req.Header.Set("Authorization", "Bearer "+credential)
		req.Header.Set("X-Reminder-Delivery", studySession)
		req.Header.Set("X-Reminder-Receipt", "received")
		switch name {
		case "body":
			req.Body = io.NopCloser(strings.NewReader("x"))
			req.ContentLength = 1
		case "duplicate":
			req.Header.Add("X-Reminder-Receipt", "played")
		case "missing":
			req.Header.Del("X-Reminder-Delivery")
		case "wrong receipt":
			req.Header.Set("X-Reminder-Receipt", "due")
		case "unknown id":
			req.Header.Set("X-Reminder-Delivery", "bad")
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != 400 {
			t.Error(name, w.Code)
		}
	}
	if calls.Load() != 5 {
		t.Fatal("unauthorized forwarding", calls.Load())
	}
	if request(s, "DELETE", tabletsPath+"/"+id, "", login(t, s, "family", "alice")).Code != 200 {
		t.Fatal("revoke")
	}
	send("GET", "", credential, 401)
	if calls.Load() != 5 {
		t.Fatal("revoked request forwarded")
	}
}
