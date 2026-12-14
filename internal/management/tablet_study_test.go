package management

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"familyrobot/internal/homework"
)

const studyRoute = "/api/tablet/homework"
const studySession = "0123456789abcdef0123456789abcdef"

type unreadPhoto struct{ read atomic.Bool }

func (p *unreadPhoto) Read([]byte) (int, error) { p.read.Store(true); return 0, io.EOF }
func (p *unreadPhoto) Close() error             { return nil }

func studyRequest(method, path, credential string) *http.Request {
	r := httptest.NewRequest(method, "http://localhost"+path, nil)
	r.Header.Set("Authorization", "Bearer "+credential)
	r.Header.Set("X-Session-ID", studySession)
	if method == "POST" && path == studyRoute {
		r.Header.Set("Content-Type", "image/jpeg")
		r.Header.Set("X-Homework-Task", "c3bd0b43-e6ff-4b11-9b88-000000000001")
		r.Header.Set("X-Homework-Request", "c3bd0b43-e6ff-4b11-9b88-000000000002")
		r.Body = io.NopCloser(strings.NewReader("jpeg"))
		r.ContentLength = 4
	}
	return r
}
func TestTabletStudyAccess(t *testing.T) {
	s, _ := tabletFixture(t)
	id, credential := bindTablet(t, s, login(t, s, "family", "alice"))
	ticket := issueTicket(t, s, credential)
	parent := login(t, s, "family", "alice")
	s.opts.PublicOrigin = onboardingOrigin
	for _, tc := range []struct {
		name   string
		code   int
		change func(*http.Request)
	}{
		{"missing", 401, func(r *http.Request) { r.Header.Del("Authorization"); r.AddCookie(parent) }},
		{"ticket", 401, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+ticket) }},
		{"query", 400, func(r *http.Request) { r.URL.RawQuery = "home=x" }},
		{"wrong-origin", 403, func(r *http.Request) { r.Header.Set("Origin", "https://other.test") }},
		{"missing-ref", 403, func(r *http.Request) { r.Header.Del("Referer") }},
		{"missing-session", 400, func(r *http.Request) { r.Header.Del("X-Session-ID") }},
		{"bad-session", 400, func(r *http.Request) { r.Header.Set("X-Session-ID", "bad") }},
		{"duplicate-session", 400, func(r *http.Request) { r.Header.Add("X-Session-ID", studySession) }},
		{"duplicate-base", 400, func(r *http.Request) { r.Header["X-Homework-Base"] = []string{"a", "b"} }},
		{"size", 413, func(r *http.Request) { r.ContentLength = homework.MaxPhotoBytes + 1 }},
		{"unknown-size", 400, func(r *http.Request) { r.ContentLength = -1 }},
		{"encoding", 415, func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }},
		{"type", 415, func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }},
		{"body-on-query", 400, func(r *http.Request) { r.Method = "GET" }},
		{"body-on-cancel", 400, func(r *http.Request) { r.URL.Path += "/cancel" }},
		{"invalid-method", 405, func(r *http.Request) { r.Method = "PUT" }},
		{"cancel-method", 405, func(r *http.Request) { r.URL.Path += "/cancel"; r.Method = "GET" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := studyRequest("POST", studyRoute, credential)
			req.Host = strings.TrimPrefix(onboardingOrigin, "https://")
			req.RemoteAddr = "127.0.0.1:1"
			req.Header.Set("X-Forwarded-Proto", "https")
			req.Header.Set("Referer", "https://servicewechat.com/"+onboardingMiniProgramID+"/12/page-frame.html")
			body := &unreadPhoto{}
			req.Body = body
			tc.change(req)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			if w.Code != tc.code || body.read.Load() {
				t.Fatalf("status %d read=%t", w.Code, body.read.Load())
			}
		})
	}
	if request(s, "DELETE", tabletsPath+"/"+id, "", parent).Code != 200 {
		t.Fatal("revoke")
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, studyRequest("GET", studyRoute, credential))
	if w.Code != 401 {
		t.Fatalf("revoked: %d", w.Code)
	}
}
func TestTabletStudyProxy(t *testing.T) {
	s, _ := tabletFixture(t)
	id, cred := bindTablet(t, s, login(t, s, "family", "alice"))
	for _, tc := range []struct {
		method, suffix string
		code           int
	}{
		{"GET", "", 200}, {"POST", "", 200}, {"POST", "/cancel", 200}, {"DELETE", "", 200}, {"POST", "", 403}, {"GET", "", 409}, {"GET", "", 302},
	} {
		t.Run(tc.method+tc.suffix, httpStudyProxyCase(s, id, cred, tc.method, tc.suffix, tc.code))
	}
}
func httpStudyProxyCase(s *Server, id, cred, method, suffix string, status int) func(*testing.T) {
	return func(t *testing.T) {
		var count atomic.Int32
		s.opts.MemoryControlSocket = memoryTestListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			count.Add(1)
			if r.Host != "voice-control" || r.Method != method || r.RequestURI != "/tablet/homework"+suffix || r.Header.Get("X-Tablet-ID") != id || r.Header.Get("X-Session-ID") != studySession || r.Header.Get("X-Homework-Base") != "base" {
				t.Error("upstream routing")
			}
			for _, name := range []string{"Authorization", "Cookie", "Origin", "Referer", "X-Other", "X-Device-ID", "X-Forwarded-For"} {
				if len(r.Header.Values(name)) != 0 {
					t.Errorf("unexpected %s", name)
				}
			}
			if status == 403 {
				w.Header().Set("Connection", "close")
				w.WriteHeader(status)
				return
			}
			if r.Method == "POST" && suffix == "" {
				body, e := io.ReadAll(r.Body)
				if e != nil || string(body) != "jpeg" || r.ContentLength != 4 || r.Header.Get("Content-Type") != "image/jpeg" || !strings.HasSuffix(r.Header.Get("X-Homework-Task"), "001") || !strings.HasSuffix(r.Header.Get("X-Homework-Request"), "002") {
					t.Error("payload or id mismatch")
				}
			}
			w.Header().Set("Set-Cookie", "unexpected=1")
			w.Header().Set("Location", "/not-allowed")
			w.WriteHeader(status)
			if status == 200 {
				io.WriteString(w, `{"status":"pending"}`)
			} else {
				io.WriteString(w, "private error")
			}
		}))
		req := studyRequest(method, studyRoute+suffix, cred)
		req.Header.Set("X-Homework-Base", "base")
		for _, name := range []string{"Cookie", "X-Tablet-ID", "X-Other", "X-Device-ID", "X-Forwarded-For"} {
			req.Header.Set(name, "untrusted")
		}
		body := &unreadPhoto{}
		if status == 403 {
			req.Body = body
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		want := status
		if status == 302 {
			want = 503
		}
		if w.Code != want || count.Load() != 1 || body.read.Load() {
			t.Fatalf("status=%d want=%d calls=%d read=%t", w.Code, want, count.Load(), body.read.Load())
		}
		if w.Header().Get("Set-Cookie") != "" || w.Header().Get("Location") != "" || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "private error") {
			t.Fatal("private headers or body")
		}
		if status == 200 && w.Body.String() != `{"status":"pending"}` {
			t.Fatal("lost status")
		}
	}
}
func TestTabletStudyRevoke(t *testing.T) {
	s, _ := tabletFixture(t)
	id, cred := bindTablet(t, s, login(t, s, "family", "alice"))
	parent := login(t, s, "family", "alice")
	entered := make(chan struct{})
	release := make(chan struct{})
	s.opts.MemoryControlSocket = memoryTestListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		io.WriteString(w, `{"hint":"old"}`)
	}))
	out := make(chan *httptest.ResponseRecorder, 1)
	go func() { w := httptest.NewRecorder(); s.ServeHTTP(w, studyRequest("GET", studyRoute, cred)); out <- w }()
	select {
	case <-entered:
	case w := <-out:
		close(release)
		t.Fatalf("did not reach private listener: %d", w.Code)
	case <-time.After(4 * time.Second):
		close(release)
		t.Fatal("not dispatched")
	}
	defer close(release)
	if request(s, "DELETE", tabletsPath+"/"+id, "", parent).Code != 200 {
		t.Fatal("revoke")
	}
	select {
	case w := <-out:
		if w.Code == 200 || strings.Contains(w.Body.String(), "old") {
			t.Fatal("late result exposed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("revoke did not terminate request")
	}
}

func TestTabletStudyRechecksPermission(t *testing.T) {
	s, _ := tabletFixture(t)
	id, cred := bindTablet(t, s, login(t, s, "family", "alice"))
	s.opts.MemoryControlSocket = memoryTestListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := (ConfigStore{s.opts.ConfigPath}).Transaction(func(c *Config) error {
			c.Accounts[0].Memberships[0].CanAddDevices = false
			return nil
		}); err != nil {
			t.Error(err)
		}
		io.WriteString(w, `{"hint":"private"}`)
	}))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, studyRequest("GET", studyRoute, cred))
	if w.Code != 401 || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("permission lost during read: %d", w.Code)
	}
	// A stale snapshot acquired before permission changed cannot reach the socket.
	s.opts.MemoryControlSocket = ""
	w = httptest.NewRecorder()
	s.tabletStudy(w, studyRequest("GET", studyRoute, cred), id)
	if w.Code != 401 {
		t.Fatalf("missing recheck before dispatch: %d", w.Code)
	}
}
