//go:build reminderintegration

package realtimelive

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"familyrobot/internal/reminder"
)

// Exercise the minute boundary on the real clock. Only the ASR transcript,
// model, tablet gateway identity and terminal audio callbacks are simulated.
// Keep this opt-in: it needs Swift, Node and the full one-minute pickup window.
func TestReminderVoiceToDelivery(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "reminder-client")
	build := exec.CommandContext(t.Context(), "swiftc", "-swift-version", "5", "-parse-as-library", "Homework.swift", "Reminders.swift", "tests/ReminderBridge.swift", "-o", bin)
	build.Dir = "../../tools/realtime-output-live"
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("Swift client build: %s", out)
	}
	for _, terminal := range []string{"mac", "tablet"} {
		for _, mode := range []string{"online", "missed"} {
			t.Run(terminal+"/"+mode, func(t *testing.T) {
				t.Parallel()
				tablet := terminal == "tablet"
				h, _ := voiceFixture(t, tablet)
				h.ws.SetReadDeadline(time.Now().Add(15 * time.Second))
				if tablet {
					h.waitStatus("empty")
				}
				due := time.Now().In(beijing).Add(20 * time.Second).Truncate(time.Minute).Add(time.Minute)
				item := prepareDelivery(t, h, due)
				h.disconnect()
				h.noPrivateRecords()
				if err := h.app.CloseActive(t.Context()); err != nil {
					t.Fatal(err)
				}

				// Recover only the temporary ledger and device registry. No new
				// conversation or microphone session may be needed for delivery.
				cfg := Config{Synthetic: true, Key: "synthetic", ReminderDevice: h.app.cfg.ReminderDevice, TabletReminders: h.app.cfg.TabletReminders}
				var calls atomic.Int32
				if tablet {
					cfg.ASRURL = tabletAudioProvider(t, "finished", new(atomic.Bool), &calls)
				}
				app := NewServer(cfg, nil, h.app.root, "delivery-test")
				defer func() {
					if err := app.CloseActive(context.Background()); err != nil {
						t.Error(err)
					}
				}()
				if err := app.InitializationError(); err != nil {
					t.Fatal(err)
				}
				store, who := app.remindersFor(h.session.rec.owner)
				if store == nil {
					t.Fatal("missing delivery store")
				}
				check := func(status string) reminder.Item {
					t.Helper()
					rows, err := store.List(who)
					if err != nil || len(rows) != 2 || rows[0].Status != reminder.Canceled || !rows[0].TriggeredAt.IsZero() || rows[0].DeliveryID != "" || rows[1].ID != item.ID || rows[1].Request != item.Request || rows[1].Status != status {
						t.Fatalf("unexpected restored ledger, want canceled and %s", status)
					}
					return rows[1]
				}
				check(reminder.Scheduled)
				wake := due
				if mode == "missed" {
					wake = due.Add(time.Minute)
				}
				select {
				case <-time.After(time.Until(wake)):
				case <-t.Context().Done():
					t.Fatal("canceled before trigger")
				}
				runDeliveryClient(t, h, app, bin, mode)
				want := reminder.Confirmed
				if mode == "missed" {
					want = reminder.Missed
				}
				got := check(want)
				if got.TriggeredAt.Before(due) || !got.TriggeredAt.Before(due.Add(time.Minute)) {
					t.Fatal("late or missing trigger")
				}
				if mode == "missed" {
					if got.DeliveryID != "" || !got.ReceivedAt.IsZero() || !got.PlayedAt.IsZero() {
						t.Fatal("replay changed delivery evidence")
					}
				} else if got.DeliveryID == "" || got.ClaimedAt.Before(got.TriggeredAt) || got.ReceivedAt.Before(got.ClaimedAt) || got.PlayedAt.Before(got.ReceivedAt) || got.FinishedAt.Before(got.PlayedAt) {
					t.Fatal("incomplete or unordered receipts")
				}
				if tablet && calls.Load() != 1 {
					t.Fatalf("synthesis count %d", calls.Load())
				}
			})
		}
	}
}

// Decline a proposal, save and cancel a second one, then keep exactly one
// reminder for the same minute. Check the ledger before every confirmation.
func prepareDelivery(t *testing.T, h *homeworkSpeechClient, due time.Time) reminder.Item {
	t.Helper()
	when := due.Format(reminderMinute)
	place := "Mac 窗口"
	if h.tablet {
		place = "和小满说话"
	}
	create := func(id, text string) {
		h.planReminder(id, "private-提醒我"+text, fmt.Sprintf(`{"intent":"create","recipient":"self","time":"%s","text":"%s"}`, when, text), "")
		h.reminderResult("preview_create", when, text, `"recipient":"self"`, place, "前台", "联网", "锁屏", "退出")
	}
	confirm := func(id, action, status string) {
		h.planReminder(id, "private-我确认", `{"intent":"confirm"}`, action)
		h.reminderResult(status, when)
	}
	create("a", "喝水")
	h.planReminder("b", "private-不要了", `{"intent":"decline"}`, "create")
	h.reminderResult("decline")
	if len(h.reminders()) != 0 {
		t.Fatal("declined reminder persisted")
	}
	create("c", "整理书包")
	if len(h.reminders()) != 0 {
		t.Fatal("created before confirmation")
	}
	confirm("d", "create", "scheduled")
	h.planReminder("e", "private-取消", fmt.Sprintf(`{"intent":"cancel","time":"%s"}`, when), "")
	h.reminderResult("preview_cancel", when, "整理书包")
	if rows := h.reminders(); len(rows) != 1 || rows[0].Status != reminder.Scheduled {
		t.Fatal("premature cancellation")
	}
	confirm("f", "cancel", "canceled")
	create("g", "喝水")
	if rows := h.reminders(); len(rows) != 1 || rows[0].Status != reminder.Canceled {
		t.Fatal("wrong cancellation or unconfirmed create")
	}
	confirm("h", "create", "scheduled")
	h.planReminder("i", "private-查询", `{"intent":"list"}`, "")
	h.reminderResult("list", `"total":1`, when, "喝水", "scheduled")
	rows := h.reminders()
	if len(rows) != 2 || rows[1].Status != reminder.Scheduled || rows[1].Recipient != "self" || rows[1].Zone != "Asia/Shanghai" || !rows[1].Due.Equal(due) || rows[1].Text != "喝水" {
		t.Fatal("incorrect scheduled item")
	}
	return rows[1]
}

func runDeliveryClient(t *testing.T, h *homeworkSpeechClient, app *Server, bin, mode string) {
	t.Helper()
	var mu sync.Mutex
	var posts []string
	handler := app.Handler()
	key, prefix := h.key, "/reminders"
	if h.tablet {
		key, prefix = strings.Repeat("a", 64), "/api/tablet/reminders"
		handler = app.TabletReminderHandler()
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("X-Session-ID") != "" || !strings.HasPrefix(r.URL.Path, prefix) {
			t.Error("unexpected delivery path or authentication")
			w.WriteHeader(403)
			return
		}
		if r.Method == http.MethodPost {
			step := strings.TrimPrefix(r.URL.Path, prefix)
			if step == "/receipt" {
				step = r.Header.Get("X-Reminder-Receipt")
			}
			mu.Lock()
			posts = append(posts, step)
			mu.Unlock()
		}
		if h.tablet {
			r.URL.Path = strings.TrimPrefix(r.URL.Path, "/api")
			r.Header.Del("Authorization")
			r.Header.Set("X-Tablet-ID", h.id)
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/live"
	run := exec.CommandContext(ctx, bin, "--delivery")
	if h.tablet {
		url = server.URL
		run = exec.CommandContext(ctx, "node", "../../web/miniprogram/tests/reminder-bridge.ts")
	}
	run.Stdin = strings.NewReader(url + "\n" + h.id + "\n" + key + "\n" + mode + "\n")
	if err := run.Run(); err != nil {
		t.Errorf("delivery client: %v", err)
	}
	want := []string{"/claim", "received", "played", "confirmed"}
	if h.tablet {
		want = slices.Insert(want, 2, "/audio")
	}
	if mode == "missed" {
		want = nil
		if h.tablet {
			want = []string{"/audio"}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(posts, want) {
		t.Fatalf("delivery steps %q want %q", posts, want)
	}
}
