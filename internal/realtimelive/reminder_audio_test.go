package realtimelive

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"familyrobot/internal/reminder"
	"github.com/gorilla/websocket"
)

func tabletAudioProvider(t *testing.T, mode string, revoked *atomic.Bool, calls *atomic.Int32) string {
	t.Helper()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		c, e := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if e != nil {
			t.Error(e)
			return
		}
		defer c.Close()
		var run, cont, end map[string]any
		if c.ReadJSON(&run) != nil || object(run["payload"])["task"] != "tts" {
			t.Error("wrong model task")
			return
		}
		id := object(run["header"])["task_id"]
		event := func(name string, output any) {
			c.WriteJSON(map[string]any{"header": map[string]any{"task_id": id, "event": name}, "payload": map[string]any{"output": output, "usage": map[string]int{"characters": 2}}})
		}
		event("task-started", nil)
		if c.ReadJSON(&cont) != nil || c.ReadJSON(&end) != nil {
			return
		}
		text := object(object(cont["payload"])["input"])["text"]
		if text != "喝水" {
			t.Error("synthesized non-ledger text")
			return
		}
		emit := func(kind string, words any) {
			event("result-generated", map[string]any{"type": kind, "original_text": text, "sentence": map[string]any{"index": 0, "words": words}})
		}
		emit("sentence-begin", nil)
		emit("sentence-synthesis", nil)
		c.WriteMessage(websocket.BinaryMessage, bytes.Repeat([]byte{1, 2}, 4800))
		if mode == "partial" {
			return
		}
		if mode == "revoke" {
			revoked.Store(true)
		}
		emit("sentence-end", []any{map[string]any{"text": text, "begin_index": 0, "end_index": 2, "begin_time": 0, "end_time": 200}})
		event("task-finished", nil)
	}))
	t.Cleanup(provider.Close)
	return "ws" + strings.TrimPrefix(provider.URL, "http")
}

func TestReminderTabletAudio(t *testing.T) {
	for _, mode := range []string{"finished", "revoke", "partial"} {
		t.Run(mode, func(t *testing.T) {
			var revoked atomic.Bool
			target := reminder.Target{Owner: "wechat_tablet:home", Device: tabletFixtureID}
			cfg := Config{Key: "synthetic", Synthetic: true, TabletReminders: func() (reminder.Target, error) {
				if revoked.Load() {
					return reminder.Target{}, nil
				}
				return target, nil
			}}
			var calls atomic.Int32
			cfg.ASRURL = tabletAudioProvider(t, mode, &revoked, &calls)
			root := t.TempDir()
			app := NewServer(cfg, nil, root, "test")
			defer func() { app.CloseActive(context.Background()) }()
			r := app.tabletReminders
			when := time.Now().Add(100 * time.Millisecond)
			row, e := r.Schedule(target, reminder.Request{Key: "a", Recipient: "self", Text: "喝水", Zone: "Asia/Shanghai", Due: when})
			if e != nil {
				t.Fatal(e)
			}
			audio := func(id, delivery string, want int) {
				t.Helper()
				req := httptest.NewRequest("POST", "/tablet/reminders/audio", nil)
				req.Header.Set("X-Tablet-ID", target.Device)
				req.Header.Set("X-Reminder-ID", id)
				if delivery != "" {
					req.Header.Set("X-Reminder-Delivery", delivery)
				}
				w := httptest.NewRecorder()
				app.TabletReminderHandler().ServeHTTP(w, req)
				if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("audio %d want %d", w.Code, want)
				}
				if want == 200 {
					var out struct {
						ID   string
						Rate int
						PCM  []byte
					}
					if json.Unmarshal(w.Body.Bytes(), &out) != nil || out.ID != id || out.Rate != 24000 || !bytes.Equal(out.PCM, bytes.Repeat([]byte{1, 2}, 4800)) {
						t.Error("wrong audio")
					}
				} else if w.Body.Len() != 0 {
					t.Fatal("error leaked private material")
				}
			}
			audio(row.ID, "", 409)
			<-time.After(time.Until(when))
			item, e := r.Claim(target, func() bool { return true })
			if e != nil || item.DeliveryID == "" {
				t.Fatal("missing claim")
			}
			audio(row.ID, item.DeliveryID, 409)
			if _, e := r.Receipt(target, item.DeliveryID, reminder.Received); e != nil {
				t.Fatal(e)
			}
			audio(row.ID, "", 409)
			audio(row.ID, strings.Repeat("e", 32), 409)
			audio(strings.Repeat("c", 32), item.DeliveryID, 409)
			if calls.Load() != 0 {
				t.Fatal("unauthorized synthesis")
			}
			audio(row.ID, item.DeliveryID, map[string]int{"finished": 200, "revoke": 403, "partial": 503}[mode])
			if mode != "revoke" {
				if err := app.CloseActive(context.Background()); err != nil {
					t.Fatal(err)
				}
				app = NewServer(cfg, nil, root, "test")
				r = app.tabletReminders
				audio(row.ID, item.DeliveryID, 429)
			}
			if mode == "finished" {
				rows, err := r.List(target)
				if err != nil || len(rows) != 1 || rows[0].Status != reminder.Received {
					t.Fatal("synthesis credited as playback")
				}
				audio(row.ID, item.DeliveryID, 429)
			}
			if calls.Load() != 1 {
				t.Fatal("unexpected synthesis count")
			}
			if mode == "finished" {
				if _, err := r.Receipt(target, item.DeliveryID, reminder.Played); err != nil {
					t.Fatal(err)
				}
				audio(row.ID, item.DeliveryID, 409)
				audio(row.ID, "", 200)
				audio(row.ID, "", 429)
				rows, err := r.List(target)
				if err != nil || len(rows) != 1 || rows[0].Status != reminder.Played || calls.Load() != 2 {
					t.Fatal("unexpected replay or confirmation")
				}
			}
		})
	}
}

func TestReminderTabletSpeechInput(t *testing.T) {
	for _, owner := range []string{"wechat_tablet:home", "mac_native"} {
		target := reminder.Target{Owner: owner, Device: tabletFixtureID}
		store, err := reminder.Open(t.TempDir(), func() (reminder.Target, error) { return target, nil })
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		v := voiceReminders{store, target, func() bool { return true }}
		for _, text := range []string{strings.Repeat("喝水。", 17), strings.Repeat("a", 257), "✨", "喝水"} {
			out, p := v.apply(context.Background(), reminderPlan{action: "create", text: text, due: time.Now().Add(time.Hour)})
			if owner != "mac_native" && text != "喝水" {
				if p != nil || out["status"] != "clarify" {
					t.Error("unspeakable tablet reminder proposed")
				}
			} else if p == nil || out["status"] != "preview_create" {
				t.Error("valid reminder rejected")
			}
		}
	}
}
