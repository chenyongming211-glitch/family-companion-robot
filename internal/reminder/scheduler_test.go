package reminder

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"familyrobot/internal/recordstore"
)

var home = Target{Owner: "wechat_tablet:home", Device: "tablet-a"}

func request(key string, at time.Time) Request {
	return Request{Key: key, Recipient: "我", Zone: "Asia/Shanghai", Due: at, Text: "整理书包"}
}
func available() bool          { return true }
func enabled() (Target, error) { return home, nil }
func mustOpen(t *testing.T, dir string, resolve func() (Target, error)) *Store {
	t.Helper()
	s, err := Open(dir, resolve)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func add(t *testing.T, s *Store, req Request) Item {
	t.Helper()
	item, err := s.Schedule(home, req)
	if err != nil || item.ID == "" || item.Status != Scheduled || item.DeliveryID != "" {
		t.Fatal("schedule", item.Status, err)
	}
	return item
}
func one(t *testing.T, s *Store, status string) Item {
	t.Helper()
	rows, e := s.List(home)
	if e != nil || len(rows) != 1 || rows[0].Status != status {
		t.Fatalf("expected one %s, got %v %v", status, rows, e)
	}
	return rows[0]
}
func move(d time.Duration) {
	<-time.After(d)
	synctest.Wait()
}

func TestReminderSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := mustOpen(t, t.TempDir(), enabled)
		defer s.Close()
		now := time.Now()
		zone := time.FixedZone("Asia/Shanghai", 8*3600)
		local := now.In(zone)
		due := time.Date(local.Year(), local.Month(), local.Day(), 19, 0, 0, 0, zone)
		if !due.After(now) {
			due = due.Add(24 * time.Hour)
		}
		req := request("session:2", due)
		for name, change := range map[string]func(*Request){
			"missing recipient": func(r *Request) { r.Recipient = "  " },
			"missing content":   func(r *Request) { r.Text = "" },
			"missing key":       func(r *Request) { r.Key = "" },
			"uncertain":         func(r *Request) { r.Due = time.Time{} },
			"wrong zone":        func(r *Request) { r.Zone = "UTC" },
			"now":               func(r *Request) { r.Due = now },
			"past":              func(r *Request) { r.Due = now.Add(-time.Second) },
		} {
			bad := req
			change(&bad)
			if _, err := s.Schedule(home, bad); !errors.Is(err, ErrInvalid) {
				t.Error(name, err)
			}
		}
		first := add(t, s, req)
		if !first.Due.Equal(due) || first.Due.Location() != time.UTC || first.Due.Hour() != 11 || first.Zone != req.Zone {
			t.Fatal("Beijing time not preserved")
		}
		retry := req
		retry.Due = due.UTC()
		if got, err := s.Schedule(home, retry); err != nil || got.ID != first.ID {
			t.Fatal("lost idempotent result", err)
		}
		retry.Text = "其他事情"
		if _, err := s.Schedule(home, retry); !errors.Is(err, ErrConflict) {
			t.Fatal("accepted different payload for same key", err)
		}
		if item, err := s.Claim(home, available); err != nil || item != (Item{}) {
			t.Fatal("early claim", err)
		}
		if _, err := s.Cancel(home, "missing"); !errors.Is(err, ErrConflict) {
			t.Fatal("canceled absent task", err)
		}
		if one(t, s, Scheduled).ID != first.ID {
			t.Fatal("unexpected duplicate")
		}
	})
}

func TestSchedulerWithoutConversation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		s := mustOpen(t, dir, enabled)
		defer func() { s.Close() }()
		due := time.Now().Add(3 * time.Second)
		req := request("a", due)
		first := add(t, s, req)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s = mustOpen(t, dir, enabled)
		move(2 * time.Second)
		one(t, s, Scheduled)
		move(time.Second)
		// Inspect the durable file via its FIFO, without a List, Claim or voice session driving the scheduler.
		snap, err := s.records.Load(context.Background(), ledgerKey)
		if err != nil {
			t.Fatal(err)
		}
		state, err := decode(snap.Data)
		if err != nil || len(state.Items) != 1 || state.Items[0].Status != Due || !state.Items[0].TriggeredAt.Equal(due) {
			t.Fatal("idle scheduler did not fire at due time", err)
		}
		if item, err := s.Claim(home, func() bool { return false }); err != nil || item != (Item{}) {
			t.Fatal("interrupted ongoing speech", err)
		}
		move(2 * time.Second)
		if !one(t, s, Due).TriggeredAt.Equal(due) {
			t.Fatal("triggered twice")
		}
		if got, err := s.Schedule(home, req); err != nil || got.ID != first.ID || got.Status != Due {
			t.Fatal("late retry scheduled again", err)
		}
		claim, err := s.Claim(home, available)
		if err != nil || claim.Status != Claimed || claim.ID != first.ID || claim.DeliveryID == "" {
			t.Fatal("claim", err)
		}
		if _, err := s.Cancel(home, first.ID); !errors.Is(err, ErrConflict) {
			t.Error("claimed item reported canceled")
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s = mustOpen(t, dir, enabled)
		if got, err := s.Claim(home, available); err != nil || got != (Item{}) {
			t.Fatal("claimed again after restart", err)
		}
		if one(t, s, Claimed).DeliveryID != claim.DeliveryID {
			t.Fatal("lost delivery")
		}
		for _, bad := range []struct{ id, status string }{{"", Received}, {"other", Received}, {claim.DeliveryID, Played}, {claim.DeliveryID, Confirmed}, {claim.DeliveryID, Missed}} {
			if _, err := s.Receipt(home, bad.id, bad.status); !errors.Is(err, ErrConflict) {
				t.Error("bad receipt accepted", bad, err)
			}
		}
		for _, status := range []string{Received, Played, Confirmed} {
			got, err := s.Receipt(home, claim.DeliveryID, status)
			if err != nil || got.Status != status || one(t, s, status) != got {
				t.Fatal("receipt", status, err)
			}
			move(time.Second)
			if again, err := s.Receipt(home, claim.DeliveryID, status); err != nil || again != got {
				t.Fatal("receipt retry changed result", err)
			}
		}
		if _, err := s.Receipt(home, claim.DeliveryID, Received); !errors.Is(err, ErrConflict) {
			t.Error("old receipt rewound delivery")
		}
		move(5 * time.Minute)
		one(t, s, Confirmed)
	})
}

func TestSchedulerMissesAndCancellation(t *testing.T) {
	for _, mode := range []string{"cancel", "cancel_due", "offline", "shutdown", "claimed", "received"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				s := mustOpen(t, dir, enabled)
				defer func() { s.Close() }()
				due := time.Now().Add(time.Second)
				first := add(t, s, request("a", due))
				if mode == "shutdown" {
					s.Close()
					move(5 * time.Minute)
					s = mustOpen(t, dir, enabled)
				} else if mode != "cancel" {
					move(time.Second)
				}
				want := Missed
				var claim Item
				switch mode {
				case "cancel", "cancel_due":
					want = Canceled
					for range 2 {
						if got, err := s.Cancel(home, first.ID); err != nil || got.Status != Canceled {
							t.Fatal("cancel", err)
						}
					}
				case "claimed", "received":
					want = Unconfirmed
					var err error
					claim, err = s.Claim(home, available)
					if err != nil || claim.DeliveryID == "" {
						t.Fatal(err)
					}
					if mode == "received" {
						if _, err = s.Receipt(home, claim.DeliveryID, Received); err != nil {
							t.Fatal(err)
						}
					}
				}
				move(5 * time.Minute)
				got := one(t, s, want)
				if !got.PlayedAt.IsZero() || (mode == "received") != (!got.ReceivedAt.IsZero()) {
					t.Fatal("invented or lost evidence")
				}
				if mode == "cancel" && !got.TriggeredAt.IsZero() {
					t.Fatal("canceled alarm fired")
				}
				if _, err := s.Receipt(home, claim.DeliveryID, Played); !errors.Is(err, ErrConflict) {
					t.Error("late receipt changed terminal state")
				}
				if x, err := s.Claim(home, available); err != nil || x != (Item{}) {
					t.Fatal("automatic replay", err)
				}
				s.Close()
				s = mustOpen(t, dir, enabled)
				if one(t, s, want) != got {
					t.Fatal("terminal state changed on restart")
				}
			})
		})
	}
}

func TestReminderBindingAndFailure(t *testing.T) {
	dir := t.TempDir()
	active := home
	var failed bool
	var mu sync.Mutex
	resolve := func() (Target, error) {
		mu.Lock()
		defer mu.Unlock()
		if failed {
			return Target{}, ErrUnavailable
		}
		return active, nil
	}
	s := mustOpen(t, dir, resolve)
	defer func() { s.Close() }()
	req := request("a", time.Now().Add(time.Hour))
	a := add(t, s, req)
	for _, wrong := range []Target{{Owner: home.Owner, Device: "tablet-b"}, {Owner: "wechat_tablet:next", Device: home.Device}, {}} {
		if rows, e := s.List(wrong); !errors.Is(e, ErrForbidden) || len(rows) != 0 {
			t.Error("cross-binding list")
		}
		if _, e := s.Schedule(wrong, req); !errors.Is(e, ErrForbidden) {
			t.Error("cross-binding schedule")
		}
		if _, e := s.Cancel(wrong, a.ID); !errors.Is(e, ErrForbidden) {
			t.Error("cross-binding cancellation")
		}
		if _, e := s.Claim(wrong, available); !errors.Is(e, ErrForbidden) {
			t.Error("cross-binding claim")
		}
		if _, e := s.Receipt(wrong, "x", Received); !errors.Is(e, ErrForbidden) {
			t.Error("cross-binding receipt")
		}
	}
	mu.Lock()
	failed = true
	mu.Unlock()
	if rows, e := s.List(home); e == nil || len(rows) != 0 {
		t.Fatal("unreadable authority exposed reminder")
	}
	mu.Lock()
	failed = false
	mu.Unlock()
	if one(t, s, Scheduled) != a {
		t.Fatal("transient read deleted reminder")
	}
	s.Close()
	mu.Lock()
	active = Target{Owner: home.Owner, Device: "tablet-b"}
	mu.Unlock()
	s = mustOpen(t, dir, resolve)
	if items, err := s.List(active); err != nil || len(items) != 0 {
		t.Fatal("new binding inherited old reminders", err)
	}
	if _, err := s.List(home); !errors.Is(err, ErrForbidden) {
		t.Fatal("old binding still active")
	}
	if e := s.records.Close(context.Background()); e != nil {
		t.Fatal(e)
	}
	if item, err := s.Schedule(active, req); err == nil || item != (Item{}) {
		t.Fatal("acknowledged failed write")
	}
}

func TestReminderDurabilityAndClaimRace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		s := mustOpen(t, dir, enabled)
		defer s.Close()
		if _, err := Open(dir, enabled); !errors.Is(err, recordstore.ErrLocked) {
			t.Fatal("two schedulers own same files", err)
		}
		first := add(t, s, request("later", time.Now().Add(2*time.Second)))
		second := add(t, s, request("first", time.Now().Add(time.Second)))
		move(3 * time.Second)
		results := make(chan Item, 16)
		for range cap(results) {
			go func() {
				item, err := s.Claim(home, available)
				if err != nil {
					t.Error(err)
				}
				results <- item
			}()
		}
		count := 0
		for range cap(results) {
			item := <-results
			if item != (Item{}) {
				count++
				if item.ID != second.ID {
					t.Error("claim order")
				}
			}
		}
		if count != 1 {
			t.Fatal("multiple concurrent claims", count)
		}
		rows, e := s.List(home)
		if e != nil || len(rows) != 2 {
			t.Fatal(e)
		}
		rows[0].Text = "mutated"
		if again, e := s.List(home); e != nil || again[0].Text == "mutated" {
			t.Error("list exposed mutable state")
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		newer := mustOpen(t, dir, enabled)
		defer newer.Close()
		if item, err := newer.Claim(home, available); err != nil || item != (Item{}) {
			t.Fatal("overlapping delivery after restart", first.ID, err)
		}
	})
}
