package realtimelive

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"familyrobot/internal/reminder"
	"familyrobot/internal/voiceidentity"
)

func TestReminderServiceDisabledAndRestricted(t *testing.T) {
	root := t.TempDir()
	v, e := voiceidentity.Open(filepath.Join(root, "devices.json"))
	if e != nil {
		t.Fatal(e)
	}
	fixture, _, e := v.Enroll("mac_fixture")
	if e != nil {
		t.Fatal(e)
	}
	for _, cfg := range []Config{{ReminderDevice: fixture.ID}, {ReminderDevice: memoryDeviceA}, {MemoryOnly: true, TabletReminders: func() (reminder.Target, error) { return reminder.Target{}, nil }}} {
		app := NewServer(cfg, nil, root, "test")
		if app.InitializationError() == nil {
			t.Error("accepted unqualified reminder startup")
		}
		app.CloseActive(context.Background())
	}
	app := NewServer(Config{}, nil, root, "test")
	defer app.CloseActive(context.Background())
	for _, tc := range []struct {
		h    http.Handler
		path string
	}{{app.Handler(), "/reminders"}, {app.TabletReminderHandler(), "/tablet/reminders"}} {
		w := httptest.NewRecorder()
		tc.h.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != 404 {
			t.Error("disabled endpoint exposed", tc.path, w.Code)
		}
	}
}

func TestReminderServiceTerminalOwnership(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		v, err := voiceidentity.Open(filepath.Join(root, "devices.json"))
		if err != nil {
			t.Fatal(err)
		}
		mac, key, err := v.Enroll("mac_native")
		if err != nil {
			t.Fatal(err)
		}
		other, otherKey, err := v.Enroll("mac_native")
		if err != nil {
			t.Fatal(err)
		}
		target := reminder.Target{Owner: "wechat_tablet:home", Device: tabletFixtureID}
		cfg := Config{ReminderDevice: mac.ID, TabletReminders: func() (reminder.Target, error) { return target, nil }}
		app := NewServer(cfg, nil, root, "test")
		defer func() { app.CloseActive(context.Background()) }()
		if e := app.InitializationError(); e != nil {
			t.Fatal(e)
		}
		tablet := func() http.Header { h := http.Header{}; h.Set("X-Tablet-ID", tabletFixtureID); return h }
		native := func() http.Header {
			h := http.Header{}
			h.Set("X-Device-ID", mac.ID)
			h.Set("Authorization", "Bearer "+key)
			return h
		}
		request := func(private bool, method, path string, h http.Header, want int) string {
			t.Helper()
			handler := app.Handler()
			if private {
				handler = app.TabletReminderHandler()
			}
			w := httptest.NewRecorder()
			req := httptest.NewRequest(method, path, nil)
			req.Header = h
			handler.ServeHTTP(w, req)
			if w.Code != want {
				t.Fatalf("%s %s code=%d want %d", method, path, w.Code, want)
			}
			if want == 200 && w.Header().Get("Cache-Control") != "no-store" {
				t.Error("cacheable reminder")
			}
			if want != 200 && strings.Contains(w.Body.String(), "private") {
				t.Error("error leaked reminder")
			}
			return w.Body.String()
		}
		owners := []Ownership{{ClientType: "mac_native", DeviceID: mac.ID}, {ClientType: tabletClient, DeviceID: tabletFixtureID}}
		for _, o := range owners {
			store, who := app.remindersFor(o)
			if store == nil || who.Device != o.DeviceID {
				t.Fatal("unavailable authorized target")
			}
			if _, err := store.Schedule(who, reminder.Request{Key: "one", Recipient: "我", Text: "private-" + o.ClientType, Zone: "Asia/Shanghai", Due: time.Now().Add(3 * time.Second)}); err != nil {
				t.Fatal(err)
			}
		}
		if err := app.CloseActive(context.Background()); err != nil {
			t.Fatal(err)
		}
		app = NewServer(cfg, nil, root, "test")
		if err := app.InitializationError(); err != nil {
			t.Fatal(err)
		}
		request(false, "GET", "/tablet/reminders", tablet(), 404)
		request(true, "GET", "/reminders", native(), 404)
		request(false, "GET", "/reminders", tablet(), 403)
		request(true, "GET", "/tablet/reminders", native(), 403)
		for _, f := range []func(http.Header){
			func(h http.Header) { h.Set("X-Device-ID", other.ID); h.Set("Authorization", "Bearer "+otherKey) },
			func(h http.Header) { h.Set("Authorization", "Bearer "+otherKey) },
			func(h http.Header) { h.Add("Authorization", "Bearer "+key) },
			func(h http.Header) { h.Set("Origin", "https://invalid.example") },
		} {
			h := native()
			f(h)
			request(false, "GET", "/reminders", h, 403)
		}
		for _, f := range []func(http.Header){
			func(h http.Header) { h.Set("X-Tablet-ID", other.ID) },
			func(h http.Header) { h.Add("X-Tablet-ID", tabletFixtureID) },
			func(h http.Header) { h.Set("Authorization", "Bearer "+key) },
		} {
			h := tablet()
			f(h)
			request(true, "GET", "/tablet/reminders", h, 403)
		}
		<-time.After(3 * time.Second)
		synctest.Wait()
		for i, o := range owners {
			private := i == 1
			base, headers := "/reminders", native
			if private {
				base, headers = "/tablet/reminders", tablet
			}
			body := request(private, "GET", base, headers(), 200)
			if !strings.Contains(body, "private-"+o.ClientType) || strings.Contains(body, "private-"+owners[1-i].ClientType) || strings.Contains(body, "delivery_id") || strings.Contains(body, `"one"`) {
				t.Fatal("list leaked or omitted private data", body)
			}
			request(private, "GET", base+"?id=other", headers(), 400)
			request(private, "GET", base+"/claim", headers(), 405)
			store, who := app.remindersFor(o)
			rows, e := store.List(who)
			if e != nil || len(rows) != 1 || rows[0].Status != reminder.Due {
				t.Fatal("wrong initial state", e)
			}
			app.mu.Lock()
			lease := app.reserveLocked(who.Device)
			app.mu.Unlock()
			if got := request(private, "POST", base+"/claim", headers(), 200); !strings.Contains(got, "empty") {
				t.Fatal("claimed while connecting", got)
			}
			app.releaseLease(lease)
			got := request(private, "POST", base+"/claim", headers(), 200)
			rows, e = store.List(who)
			if e != nil || len(rows) != 1 || rows[0].Status != reminder.Claimed || !strings.Contains(got, rows[0].DeliveryID) || !strings.Contains(got, "private-"+o.ClientType) {
				t.Fatal("not claimed", got, e)
			}
			if got := request(private, "POST", base+"/claim", headers(), 200); !strings.Contains(got, "empty") {
				t.Fatal("duplicate claim", got)
			}
			id := rows[0].DeliveryID
			if strings.Contains(request(private, "GET", base, headers(), 200), id) {
				t.Fatal("list exposes receipt authority")
			}
			for _, state := range []string{"played", "received", "played", "confirmed"} {
				h := headers()
				h.Set("X-Reminder-Delivery", id)
				h.Set("X-Reminder-Receipt", state)
				want := 200
				if rows[0].Status == reminder.Claimed && state == reminder.Played {
					want = 409
				}
				request(private, "POST", base+"/receipt", h, want)
				rows, e = store.List(who)
				if e != nil || want == 200 && rows[0].Status != state {
					t.Fatal("receipt not saved", e)
				}
			}
			item, e := store.Schedule(who, reminder.Request{Key: "two", Recipient: "我", Text: "private-cancel", Zone: "Asia/Shanghai", Due: time.Now().Add(time.Hour)})
			if e != nil {
				t.Fatal(e)
			}
			h := headers()
			h.Set("X-Reminder-ID", item.ID)
			request(private, "POST", base+"/cancel", h, 200)
			if _, e := store.Receipt(who, item.ID, reminder.Played); !errors.Is(e, reminder.ErrConflict) {
				t.Fatal("canceled reminder got receipt")
			}
			rows, e = store.List(who)
			if e != nil || len(rows) != 2 || rows[1].Status != reminder.Canceled {
				t.Fatal("not canceled")
			}
		}
		target = reminder.Target{}
		request(true, "GET", "/tablet/reminders", tablet(), 403)
		request(false, "GET", "/reminders", native(), 200)
	})
}

func TestReminderServiceSpeechBusy(t *testing.T) {
	cfg := Config{TabletReminders: func() (reminder.Target, error) {
		return reminder.Target{Owner: "wechat_tablet:home", Device: tabletFixtureID}, nil
	}}
	app := NewServer(cfg, nil, t.TempDir(), "test")
	defer app.CloseActive(context.Background())
	socket, _ := testSocket(t)
	owner := Ownership{ClientType: tabletClient, DeviceID: tabletFixtureID}
	app.mu.Lock()
	lease := app.reserveLocked(owner.DeviceID)
	app.mu.Unlock()
	defer app.releaseLease(lease)
	if !app.attachLease(lease, socket) {
		t.Fatal("no lease")
	}
	dir, err := app.sessionDirectory(owner)
	if err != nil {
		t.Fatal(err)
	}
	session := app.newSession(socket, dir)
	defer session.cancel()
	check := func(want bool) {
		t.Helper()
		if app.reminderBusy(owner.DeviceID) != want || app.reminderBusy(memoryDeviceB) {
			t.Fatal("incorrect foreground availability", want)
		}
	}
	check(false)
	session.lastInput = &pendingInput{}
	check(true)
	session.lastInput = nil
	rt := session.addTurn()
	check(true)
	rt.turn.SealForDrain()
	session.output = nil
	check(true)
	rt.turn.MarkDrainDone()
	check(false)
	session.cancel()
	check(true)
}

// A slow authority read can span both a user starting to talk and a deadline.
// A pickup must observe an instant that is both due and idle.
func TestReminderServiceBusyDuringAuthorityRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		target := reminder.Target{Owner: "wechat_tablet:home", Device: tabletFixtureID}
		entered, release := make(chan struct{}), make(chan struct{})
		checks := 0
		cfg := Config{TabletReminders: func() (reminder.Target, error) {
			if checks > 0 {
				checks--
				if checks == 0 {
					close(entered)
					<-release
				}
			}
			return target, nil
		}}
		app := NewServer(cfg, nil, t.TempDir(), "test")
		defer app.CloseActive(context.Background())
		session := &Session{ctx: context.Background()}
		app.mu.Lock()
		l := app.reserveLocked(target.Device)
		l.reminderSession = session
		app.mu.Unlock()
		defer app.releaseLease(l)
		if _, err := app.tabletReminders.Schedule(target, reminder.Request{Key: "late", Recipient: "我", Text: "整理书包", Zone: "Asia/Shanghai", Due: time.Now().Add(500 * time.Millisecond)}); err != nil {
			t.Fatal(err)
		}
		checks = 2 // request binding, then locked store validation
		claim := func() string {
			w := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/tablet/reminders/claim", nil)
			req.Header.Set("X-Tablet-ID", target.Device)
			app.TabletReminderHandler().ServeHTTP(w, req)
			if w.Code != 200 {
				t.Error("claim failed", w.Code)
			}
			return w.Body.String()
		}
		done := make(chan string, 1)
		go func() { done <- claim() }()
		select {
		case <-entered:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("no authorization check")
		}
		session.mu.Lock()
		session.lastInput = &pendingInput{}
		session.mu.Unlock()
		<-time.After(500 * time.Millisecond)
		close(release)
		if got := <-done; !strings.Contains(got, "empty") {
			t.Fatal("claimed from stale idle state")
		}
		session.mu.Lock()
		session.lastInput = nil
		session.mu.Unlock()
		if got := claim(); !strings.Contains(got, "delivery_id") {
			t.Fatal("idle pickup lost")
		}
		if got := claim(); !strings.Contains(got, "empty") {
			t.Fatal("idle pickup repeated")
		}
	})
}
