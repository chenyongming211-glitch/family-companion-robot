package realtimelive

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// A client-initiated transport close ends the session. Run must mark the
// transport closed before teardown goroutines such as generation, interrupt or
// device control can report a failure; otherwise a normal disconnect is
// recorded as session_error and the close reason is overwritten.
func TestRunMarksTransportClosedBeforeTeardownFailures(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, e := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if e != nil {
			return
		}
		defer c.Close()
		c.WriteJSON(map[string]any{"type": "session.created"})
		for i := 0; i < 2; i++ {
			var request map[string]any
			if c.ReadJSON(&request) != nil {
				return
			}
			session := map[string]any{}
			if i == 0 {
				session["enable_search"] = false
			}
			c.WriteJSON(map[string]any{"type": "session.updated", "session": session})
		}
		for {
			if _, _, e := c.ReadMessage(); e != nil {
				return
			}
		}
	}))
	defer provider.Close()
	server, client := testSocket(t)
	dir := t.TempDir()
	scope := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	info := SessionInfo{Ownership: Ownership{DeviceID: "dev_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", SessionID: scope, ClientType: "mac_fixture"}, SchemaVersion: 1, StartedAt: time.Now().UTC()}
	if e := privateJSON(filepath.Join(dir, "session.json"), info); e != nil {
		t.Fatal(e)
	}
	s := NewSession(server, Config{URL: "ws" + strings.TrimPrefix(provider.URL, "http")}, dir, nil)
	done := make(chan error, 1)
	go func() { done <- s.Run() }()
	client.SetReadDeadline(time.Now().Add(2 * time.Second))
	var ready map[string]any
	if e := client.ReadJSON(&ready); e != nil {
		t.Fatal("ready missing", e)
	}
	client.SetReadDeadline(time.Time{})
	// Abrupt disconnect: no normal close frame, like a killed client process.
	_ = client.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after the client transport closed")
	}
	// A teardown goroutine that raced the close must not relabel the session.
	s.fail()
	if got := s.terminalFailure(); got != "" {
		t.Fatalf("late failure after transport close = %q, want empty", got)
	}
	final, e := ReadSessionInfo(dir)
	if e != nil || final.EndReason == "session_error" {
		t.Fatalf("normal disconnect recorded as %q (err=%v)", final.EndReason, e)
	}
}
