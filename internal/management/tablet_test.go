package management

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const tabletsPath = "/api/family/tablets"
const bindA = `{"family_id":"home-a"}`

func tabletFixture(t *testing.T) (*Server, *time.Time) {
	t.Helper()
	s, now := httpFixture(t)
	s.opts.ConfigPath = filepath.Join(t.TempDir(), "config.json")
	s.opts.MemoryControlSocket = filepath.Join(t.TempDir(), "voice.sock")
	s.cfg.Accounts[0].Memberships[0].CanAddDevices = true
	s.cfg.Accounts[1].Memberships[0].CanAddDevices = true
	if e := WritePrivateConfig(s.opts.ConfigPath, s.cfg); e != nil {
		t.Fatal(e)
	}
	return s, now
}

func bindTablet(t *testing.T, s *Server, cookie *http.Cookie) (string, string) {
	t.Helper()
	w := request(s, "POST", tabletsPath, bindA, cookie)
	if w.Code != 200 {
		t.Fatalf("bind status %d", w.Code)
	}
	var v map[string]string
	if json.Unmarshal(w.Body.Bytes(), &v) != nil || len(v) != 2 || !device.MatchString(v["device_id"]) || !digest.MatchString(v["credential"]) {
		t.Fatal("bad credentials response")
	}
	cs := w.Result().Cookies()
	if len(cs) != 1 || cs[0].Name != cookie.Name || cs[0].MaxAge != -1 || cs[0].Path != cookie.Path || cs[0].Value != "" {
		t.Fatal("management cookie not cleared")
	}
	if request(s, "GET", "/api/family/session", "", cookie).Code != 401 {
		t.Fatal("management session still usable")
	}
	return v["device_id"], v["credential"]
}

func tabletRequest(s *Server, method, path, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://localhost"+path, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func issueTicket(t *testing.T, s *Server, token string) string {
	t.Helper()
	w := tabletRequest(s, "POST", "/api/tablet/ticket", token)
	var v map[string]string
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || len(v) != 1 || !digest.MatchString(v["ticket"]) || v["ticket"] == token {
		t.Fatalf("bad ticket response %d", w.Code)
	}
	return v["ticket"]
}

func TestTabletBinding(t *testing.T) {
	s, _ := tabletFixture(t)
	a := login(t, s, "family", "alice")
	b := login(t, s, "family", "bob")
	member := login(t, s, "family", "metadata")
	for _, c := range []*http.Cookie{b, member} {
		if request(s, "POST", tabletsPath, bindA, c).Code != 403 {
			t.Fatal("unauthorized bind")
		}
	}
	id, credential := bindTablet(t, s, a)
	raw, err := os.ReadFile(s.opts.ConfigPath)
	if err != nil || strings.Contains(string(raw), credential) || !strings.Contains(string(raw), secretDigest(credential)) {
		t.Fatal("credential storage")
	}
	a = login(t, s, "family", "alice")
	if request(s, "POST", tabletsPath, bindA, a).Code != 409 {
		t.Fatal("binding replaced")
	}
	for _, c := range []*http.Cookie{b, member} {
		if strings.TrimSpace(request(s, "GET", tabletsPath, "", c).Body.String()) != `{"tablets":[]}` ||
			request(s, "DELETE", tabletsPath+"/"+id, "", c).Code != 404 {
			t.Fatal("unauthorized list or delete")
		}
	}
	w := request(s, "GET", tabletsPath, "", a)
	var list map[string][]map[string]string
	if json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list) != 1 || len(list["tablets"]) != 1 || len(list["tablets"][0]) != 2 ||
		list["tablets"][0]["device_id"] != id || list["tablets"][0]["family_id"] != "home-a" {
		t.Fatal("family tablet list")
	}
	if strings.Contains(request(s, "GET", "/api/family/devices", "", a).Body.String(), id) {
		t.Fatal("tablet registered as hardware")
	}
	ticket := issueTicket(t, s, credential)
	for _, token := range []string{credential, ticket} {
		if tabletRequest(s, "GET", "/api/family/devices", token).Code != 401 ||
			request(s, "GET", "/api/family/session", "", &http.Cookie{Name: a.Name, Value: token}).Code != 401 {
			t.Fatal("tablet granted management access")
		}
	}
	if request(s, "POST", "/api/tablet/ticket", "{}", a).Code != 401 ||
		tabletRequest(s, "POST", "/api/tablet/ticket", ticket).Code != 401 {
		t.Fatal("session or ticket accepted as credential")
	}
	if request(s, "DELETE", tabletsPath+"/"+id, "", a).Code != 200 {
		t.Fatal("delete")
	}
	next, nextCredential := bindTablet(t, s, a)
	if next == id || nextCredential == credential || tabletRequest(s, "POST", "/api/tablet/ticket", credential).Code != 401 {
		t.Fatal("old binding survived rebind")
	}
	a = login(t, s, "family", "alice")
	if request(s, "DELETE", tabletsPath+"/"+id, "", a).Code != 404 {
		t.Fatal("stale delete affected new binding")
	}
	issueTicket(t, s, nextCredential)
}

func TestTabletOriginAndDisabled(t *testing.T) {
	s, _ := tabletFixture(t)
	s.opts.PublicOrigin = onboardingOrigin
	const ref = "https://servicewechat.com/" + onboardingMiniProgramID + "/12/page-frame.html"
	for _, path := range []string{tabletsPath, tabletsPath + "/" + s.cfg.Devices[0].ID, "/api/tablet/ticket", "/api/tablet/live"} {
		method := "POST"
		if strings.HasPrefix(path, tabletsPath+"/") {
			method = "DELETE"
		} else if path == "/api/tablet/live" {
			method = "GET"
		}
		for _, tt := range []struct {
			origin, referer string
			want            int
		}{
			{"", ref, 401},
			{"https://evil.test", ref, 403},
			{"", strings.Replace(ref, onboardingMiniProgramID, "wxother", 1), 403},
			{"", "", 403},
		} {
			r := httptest.NewRequest(method, onboardingOrigin+path, nil)
			r.RemoteAddr = "127.0.0.1:1"
			r.Header.Set("X-Forwarded-Proto", "https")
			r.Header.Set("Sec-Fetch-Site", "cross-site")
			r.Header.Set("Origin", tt.origin)
			r.Header.Set("Referer", tt.referer)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != tt.want {
				t.Fatalf("%s origin=%q ref=%q status=%d want=%d", path, tt.origin, tt.referer, w.Code, tt.want)
			}
		}
	}
	a := login(t, s, "family", "alice")
	socket := s.opts.MemoryControlSocket
	s.opts.MemoryControlSocket = ""
	if request(s, "POST", tabletsPath, bindA, a).Code != 404 || request(s, "POST", "/api/tablet/ticket", "{}", nil).Code != 404 {
		t.Fatal("enabled without socket")
	}
	s.opts.MemoryControlSocket, s.opts.ConfigPath = socket, ""
	if request(s, "POST", tabletsPath, bindA, a).Code != 404 || request(s, "GET", "/api/tablet/live", "", nil).Code != 404 {
		t.Fatal("enabled without config")
	}
}

func TestTabletGuardAndConfig(t *testing.T) {
	s, _ := tabletFixture(t)
	id, credential := bindTablet(t, s, login(t, s, "family", "alice"))
	guard := NewTabletGuard(s.opts.ConfigPath)
	if !guard(id) || guard(s.cfg.Devices[0].ID) {
		t.Fatal("guard confuses tablet and hardware")
	}
	c, err := LoadConfig(s.opts.ConfigPath)
	if err != nil || len(c.Tablets) != 1 {
		t.Fatal("missing config")
	}
	b := c.Tablets[0]
	for _, invalid := range []TabletBinding{
		{DeviceID: c.Devices[0].ID, FamilyID: b.FamilyID, ActorID: b.ActorID, CredentialDigest: b.CredentialDigest},
		{DeviceID: id, FamilyID: b.FamilyID, ActorID: b.ActorID, CredentialDigest: "invalid"},
	} {
		c.Tablets[0] = invalid
		if ValidateConfig(c) == nil {
			t.Fatal("invalid tablet accepted")
		}
	}
	c.Tablets[0] = b
	if err := (ConfigStore{s.opts.ConfigPath}).Transaction(func(c *Config) error {
		c.Accounts[0].Memberships[0].CanAddDevices = false
		return nil
	}); err != nil || guard(id) || tabletRequest(s, "POST", "/api/tablet/ticket", credential).Code != 401 {
		t.Fatal("permission check", err)
	}
	if err := (ConfigStore{s.opts.ConfigPath}).Transaction(func(c *Config) error {
		c.Accounts = c.Accounts[1:]
		return nil
	}); err != nil || guard(id) || tabletRequest(s, "POST", "/api/tablet/ticket", credential).Code != 401 {
		t.Fatal("authorizing member removed", err)
	}
}

func TestTabletProxy(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("private root socket")
	}
	s, now := tabletFixture(t)
	id, credential := bindTablet(t, s, login(t, s, "family", "alice"))
	a := login(t, s, "family", "alice")
	seen := make(chan *http.Request, 8)
	s.opts.MemoryControlSocket = memoryTestListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Clone(r.Context())
		upgrader := websocket.Upgrader{}
		conn, e := upgrader.Upgrade(w, r, nil)
		if e != nil {
			return
		}
		defer conn.Close()
		conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, _, _ = conn.ReadMessage()
	}))
	web := httptest.NewServer(s)
	defer web.Close()
	dial := func(token, suffix string) (*websocket.Conn, int) {
		headers := http.Header{}
		headers.Set("Authorization", "Bearer "+token)
		headers.Set("Cookie", a.String())
		headers.Set("X-Tablet-ID", s.cfg.Devices[0].ID)
		headers.Set("X-Forwarded-For", "198.51.100.1")
		headers.Set("X-Other", "forbidden")
		headers.Set("Sec-WebSocket-Protocol", "forbidden")
		ws, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(web.URL, "http")+"/api/tablet/live"+suffix, headers)
		if resp == nil {
			t.Errorf("missing handshake response: %v", err)
			return nil, 0
		}
		resp.Body.Close()
		return ws, resp.StatusCode
	}
	expired := issueTicket(t, s, credential)
	*now = now.Add(30 * time.Second)
	if _, code := dial(expired, ""); code != 401 {
		t.Fatal("expired ticket accepted", code)
	}
	if _, code := dial(credential, ""); code != 401 {
		t.Fatal("credential accepted in place of ticket")
	}
	ticket := issueTicket(t, s, credential)
	if _, code := dial(ticket, "?device_id=other"); code != 400 {
		t.Fatal("query accepted", code)
	}
	results := make(chan *websocket.Conn, 2)
	for range 2 {
		go func() {
			c, code := dial(ticket, "")
			if code != 101 && code != 401 {
				t.Errorf("handshake status %d", code)
			}
			results <- c
		}()
	}
	c, other := <-results, <-results
	if c == nil {
		c, other = other, c
	}
	if c == nil || other != nil {
		t.Fatal("expected exactly one connection")
	}
	defer c.Close()
	r := <-seen
	if r.Host != "voice-control" || r.RequestURI != "/tablet/live" || r.Header.Get("X-Tablet-ID") != id {
		t.Fatal("wrong upstream identity or endpoint")
	}
	for k := range r.Header {
		switch k {
		case "X-Tablet-Id", "Sec-Websocket-Key", "Sec-Websocket-Version", "Connection", "Upgrade":
		default:
			t.Error("unexpected proxied header", k)
		}
	}
	old := issueTicket(t, s, credential)
	if request(s, "DELETE", tabletsPath+"/"+id, "", a).Code != 200 {
		t.Fatal("revoke failed")
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, e := c.ReadMessage(); e == nil || os.IsTimeout(e) {
		t.Fatal("live proxy survived revoke", e)
	}
	_, credential = bindTablet(t, s, a)
	if _, code := dial(old, ""); code != 401 {
		t.Fatal("stale ticket accepted")
	}
	recheck := issueTicket(t, s, credential)
	if e := (ConfigStore{s.opts.ConfigPath}).Transaction(func(c *Config) error {
		c.Accounts[0].Memberships = nil
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if _, code := dial(recheck, ""); code != 401 {
		t.Fatal("missing upgrade authorization recheck", code)
	}
}

func TestTabletTicketWindow(t *testing.T) {
	s, now := tabletFixture(t)
	id, token := bindTablet(t, s, login(t, s, "family", "alice"))
	previous := issueTicket(t, s, token)
	latest := issueTicket(t, s, token)
	key := sha256.Sum256([]byte(latest))
	if previous == latest || len(s.tabletTickets) != 1 || s.tabletTickets[key].id != id ||
		!s.tabletTickets[key].expires.Equal(now.Add(30*time.Second)) {
		t.Fatal("ticket digest, lifetime or pending window")
	}
	// Simulate a full set of still-live tickets for other terminals.
	delete(s.tabletTickets, key)
	for i := range 1024 {
		s.tabletTickets[sha256.Sum256([]byte(strconv.Itoa(i)))] = tabletTicket{"other", now.Add(30 * time.Second)}
	}
	if tabletRequest(s, "POST", "/api/tablet/ticket", token).Code != 503 {
		t.Fatal("ticket limit ignored")
	}
	*now = now.Add(30 * time.Second)
	issueTicket(t, s, token)
	if len(s.tabletTickets) != 1 {
		t.Fatal("expired tickets not pruned")
	}
}

func TestTabletLatestConfig(t *testing.T) {
	s, _ := tabletFixture(t)
	id, _ := bindTablet(t, s, login(t, s, "family", "alice"))
	a := login(t, s, "family", "alice")
	before, err := s.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if err := (ConfigStore{s.opts.ConfigPath}).Transaction(func(c *Config) error {
		c.Accounts[0].Memberships[0].CanAddDevices = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The HTTP request was authenticated before the permission change.
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"DELETE", tabletsPath + "/" + id, 404},
		{"POST", tabletsPath, 403},
	} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(bindA))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(a)
		r = r.WithContext(context.WithValue(r.Context(), configContextKey{}, before))
		w := httptest.NewRecorder()
		s.familyTablets(w, r, before, "alice")
		if w.Code != tc.want {
			t.Fatalf("stale %s got status %d", tc.method, w.Code)
		}
	}
}

func TestTabletTicketRevokeDuringBody(t *testing.T) {
	s, _ := tabletFixture(t)
	id, credential := bindTablet(t, s, login(t, s, "family", "alice"))
	a := login(t, s, "family", "alice")
	body, writer := io.Pipe()
	defer writer.Close()
	r := httptest.NewRequest("POST", "/api/tablet/ticket", body)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+credential)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer body.Close()
		s.ServeHTTP(w, r)
	}()
	// Pipe writes block until read. The initial request snapshot has now
	// been taken, but the handler cannot finish decoding until after DELETE.
	if _, err := io.WriteString(writer, "{"); err != nil {
		t.Fatal(err)
	}
	if got := request(s, "DELETE", tabletsPath+"/"+id, "", a).Code; got != 200 {
		t.Fatal("delete status", got)
	}
	if _, err := io.WriteString(writer, "}"); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	<-done
	if w.Code != 401 || len(s.tabletTickets) != 0 || strings.Contains(w.Body.String(), "ticket") {
		t.Fatalf("ticket after revoke: status=%d pending=%d", w.Code, len(s.tabletTickets))
	}
}
