package reminder

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"familyrobot/internal/recordstore"
)

func TestReminderBindingChangeWhileSaving(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		current := home
		revokeOnRead := 0
		resolve := func() (Target, error) {
			if revokeOnRead > 0 {
				revokeOnRead--
				if revokeOnRead == 0 {
					current = Target{}
				}
			}
			return current, nil
		}
		dir := t.TempDir()
		s := mustOpen(t, dir, resolve)
		defer s.Close()
		add(t, s, request("a", time.Now().Add(time.Second)))
		move(time.Second)
		revokeOnRead = 2
		got, err := s.Claim(home, false)
		if !errors.Is(err, ErrForbidden) || got != (Item{}) {
			t.Error("revoked target received delivery")
		}
		move(time.Second)
		if _, err := s.records.Load(context.Background(), ledgerKey); !errors.Is(err, recordstore.ErrNotFound) {
			t.Error("retired binding still has a snapshot", err)
		}
	})
}

func TestReminderDeclinesInvalidSnapshots(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir, enabled)
	r := add(t, s, request("a", time.Now().Add(time.Hour)))
	s.Close()
	for _, mode := range []string{"rearmed", "duplicate", "bad state", "missing id", "overflow", "unknown version"} {
		t.Run(mode, func(t *testing.T) {
			items := []Item{r}
			switch mode {
			case "rearmed":
				items[0].DeliveryID = token()
			case "duplicate":
				items = append(items, r)
			case "bad state":
				items[0].Status = Played
			case "missing id":
				items[0].ID = ""
			case "overflow":
				items[0].Text = strings.Repeat("a", 513)
			case "unknown version":
				items[0].Status = "future"
			}
			raw, err := json.Marshal(ledger{Target: home, Items: items})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = decode(raw); !errors.Is(err, recordstore.ErrCorrupt) {
				t.Error("accepted invalid state", mode, err)
			}
		})
	}
}

func TestSchedulerWindowsAndCleanup(t *testing.T) {
	now := time.Now().UTC()
	rows := ledger{Items: []Item{
		{Status: Scheduled, Request: request("soon", now)},
		{Status: Scheduled, Request: request("later", now.Add(30*24*time.Hour))},
		{Status: Received, ClaimedAt: now},
	}}
	rows.advance(now)
	if rows.Items[0].Status != Due {
		t.Fatal("not due on boundary")
	}
	rows.advance(now.Add(pickupWindow - time.Nanosecond))
	if rows.Items[0].Status != Due {
		t.Fatal("missed early")
	}
	rows.advance(now.Add(pickupWindow))
	if rows.Items[0].Status != Missed {
		t.Fatal("late pickup")
	}
	rows.advance(now.Add(receiptWindow - time.Nanosecond))
	if rows.Items[2].Status != Received {
		t.Fatal("lost active delivery")
	}
	rows.advance(now.Add(receiptWindow))
	if rows.Items[2].Status != Unconfirmed {
		t.Fatal("never expired")
	}
	rows.advance(now.Add(historyWindow))
	if len(rows.Items) != 3 {
		t.Fatal("pruned too early")
	}
	rows.advance(now.Add(receiptWindow + historyWindow))
	if len(rows.Items) != 1 || rows.Items[0].Key != "later" {
		t.Fatal("incorrect retention")
	}
}

func TestReminderFailedClaimNeverConfirms(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		s := mustOpen(t, dir, enabled)
		defer s.Close()
		add(t, s, request("a", time.Now().Add(time.Second)))
		move(time.Second)
		if err := s.records.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		if item, err := s.Claim(home, false); !errors.Is(err, ErrUnavailable) || item != (Item{}) {
			t.Fatal("unpersisted delivery handed out")
		}
		if s.data.Items[0].Status != Due {
			t.Fatal("failed save changed active snapshot")
		}
	})
}

func TestReminderListAfterTransitionIsACopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := mustOpen(t, t.TempDir(), enabled)
		defer s.Close()
		starting := add(t, s, request("a", time.Now().Add(time.Millisecond)))
		// The first read advances the reminder before the next one-second tick.
		move(time.Millisecond)
		rows, err := s.List(home)
		if err != nil || len(rows) != 1 || rows[0].Status != Due {
			t.Fatal("missing due item", err)
		}
		rows[0].Text = "changed"
		if one(t, s, Due).Text != starting.Text {
			t.Fatal("mutable state exposed after transition")
		}
	})
}
