//go:build swiftintegration

package realtimelive

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"familyrobot/internal/reminder"
	"familyrobot/internal/voiceidentity"
)

// Real foreground requests with synthetic audio completion. No live session,
// chat ticket, model connection, or microphone is available to this client.
func TestSwiftReminderBridge(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "reminder-client")
	build := exec.CommandContext(t.Context(), "swiftc", "-swift-version", "5", "-parse-as-library", "Homework.swift", "Reminders.swift", "tests/ReminderBridge.swift", "-o", bin)
	build.Dir = "../../tools/realtime-output-live"
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("Swift client build: %s", out)
	}
	devices, err := voiceidentity.Open(filepath.Join(root, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	mac, secret, err := devices.Enroll("mac_native")
	if err != nil {
		t.Fatal(err)
	}
	app := NewServer(Config{ReminderDevice: mac.ID}, nil, root, "test")
	defer app.CloseActive(context.Background())
	if err := app.InitializationError(); err != nil {
		t.Fatal(err)
	}
	store, target := app.remindersFor(Ownership{ClientType: "mac_native", DeviceID: mac.ID})
	var mu sync.Mutex
	var actions []string
	handler := app.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("X-Session-ID")) != 0 || !strings.HasPrefix(r.URL.Path, "/reminders") || r.URL.RawQuery != "" {
			t.Error("unexpected chat or session scope")
			w.WriteHeader(400)
			return
		}
		if r.Method == "POST" {
			mu.Lock()
			actions = append(actions, r.URL.Path+"="+r.Header.Get("X-Reminder-Receipt"))
			mu.Unlock()
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	due := time.Now().Add(100 * time.Millisecond)
	_, err = store.Schedule(target, reminder.Request{Key: "sample", Recipient: "self", Text: "桥接测试", Zone: "Asia/Shanghai", Due: due})
	if err != nil {
		t.Fatal(err)
	}
	<-time.After(time.Until(due))
	rows, err := store.List(target)
	if err != nil || len(rows) != 1 || rows[0].Status != reminder.Due {
		t.Fatal("not due")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	run := exec.CommandContext(ctx, bin)
	run.Stdin = strings.NewReader("ws" + strings.TrimPrefix(server.URL, "http") + "/live\n" + mac.ID + "\n" + secret + "\n")
	if err := run.Run(); err != nil {
		t.Fatalf("reminder bridge: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(actions, ",") != "/reminders/claim=,/reminders/receipt=received,/reminders/receipt=played,/reminders/receipt=confirmed" {
		t.Fatalf("wrong delivery order %q", actions)
	}
	rows, err = store.List(target)
	if err != nil || len(rows) != 1 || rows[0].Status != reminder.Confirmed || rows[0].PlayedAt.IsZero() || rows[0].ReceivedAt.IsZero() {
		t.Fatal("missing durable receipt")
	}
}

// Pass the real server offer through the portable Swift client. Its inbox
// reads the authenticated list over loopback before returning a control frame.
func TestSwiftReminderOffer(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "offer-client")
	build := exec.CommandContext(t.Context(), "swiftc", "-swift-version", "5", "-parse-as-library", "Homework.swift", "Reminders.swift", "tests/ReminderBridge.swift", "-o", bin)
	build.Dir = "../../tools/realtime-output-live"
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("Swift client build: %s", out)
	}
	h, _ := offeredVoice(t, false)
	raw, err := json.Marshal(h.ready)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	run := exec.CommandContext(ctx, bin, "--offer")
	run.Stdin = strings.NewReader("ws" + strings.TrimPrefix(h.server.URL, "http") + "/live\n" + h.id + "\n" + h.key + "\n" + string(raw) + "\n")
	frame, err := run.Output()
	if err != nil {
		t.Fatal(err)
	}
	h.ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err = h.ws.WriteMessage(1, frame); err != nil {
		t.Fatal(err)
	}
	var ack map[string]any
	if err = h.ws.ReadJSON(&ack); err != nil || ack["type"] != "status" || ack["code"] != "reminder_ready" || ack["session_id"] != h.sessionID {
		t.Fatal("Swift offer not acknowledged", err)
	}
	h.planReminder("list", "private-list", `{"intent":"list"}`, "")
	h.reminderResult("list")
	h.noPrivateRecords()
}
