package reminder

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"
)

const (
	Scheduled     = "scheduled"
	Due           = "due"
	Claimed       = "claimed"
	Received      = "received"
	Played        = "played"
	Confirmed     = "confirmed"
	Missed        = "missed"
	Unconfirmed   = "unconfirmed"
	Canceled      = "canceled"
	pickupWindow  = time.Minute
	receiptWindow = 2 * time.Minute
)

func (s *Store) run() {
	defer close(s.done)
	clock := time.NewTicker(time.Second)
	defer clock.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-clock.C:
			// Operations also reconcile against the current clock and binding, so a
			// delayed tick or temporary authority failure cannot extend a deadline.
			_ = s.update(nil, nil)
		}
	}
}

func (r Item) inFlight() bool { return r.Status == Claimed || r.Status == Received }
func (d *ledger) advance(now time.Time) {
	for i := range d.Items {
		r := &d.Items[i]
		if r.Status == Scheduled && !now.Before(r.Due) {
			r.Status, r.TriggeredAt = Due, now
		}
		if r.Status == Due && !now.Before(r.Due.Add(pickupWindow)) {
			r.Status, r.FinishedAt = Missed, now
		}
		if r.inFlight() && !now.Before(r.ClaimedAt.Add(receiptWindow)) {
			r.Status, r.FinishedAt = Unconfirmed, now
		}
	}
	d.Retired = slices.DeleteFunc(d.Retired, func(r withdrawn) bool { return !now.Before(r.Until) })
	d.Items = slices.DeleteFunc(d.Items, func(r Item) bool {
		if r.FinishedAt.IsZero() || now.Before(r.FinishedAt.Add(historyWindow)) {
			return false
		}
		if r.Status == Canceled && now.Before(r.Due) {
			d.Retired = append(d.Retired, withdrawn{KeyHash: sha256.Sum256([]byte(r.Key)), Until: r.Due})
		}
		return true
	})
}

// Claim returns the oldest eligible reminder, or a zero Item. Persist a
// unique delivery before exposing it. A lost response cannot cause auto-replay.
func (s *Store) Claim(who Target, ready func() bool) (Item, error) {
	var result Item
	err := s.update(&who, func(d *ledger, now time.Time) error {
		var first *Item
		for i := range d.Items {
			r := &d.Items[i]
			if r.inFlight() {
				return nil
			}
			if r.Status == Due && !now.Before(r.Due) && (first == nil || r.Due.Before(first.Due)) {
				first = r
			}
		}
		// Readiness must be checked after locked authorization and the due
		// transition. The callback must not block or re-enter the store.
		if first != nil && ready != nil && ready() {
			first.Status, first.DeliveryID, first.ClaimedAt = Claimed, token(), now
			result = *first
		}
		return nil
	})
	if err != nil {
		return Item{}, err
	}
	return result, nil
}

// ReserveAudio persists an automatic synthesis attempt before provider I/O.
// A crash or uncertain provider outcome must never re-arm that delivery.
func (s *Store) ReserveAudio(who Target, id, delivery string) (bool, error) {
	reserved := false
	err := s.update(&who, func(d *ledger, _ time.Time) error {
		for i := range d.Items {
			r := &d.Items[i]
			if r.ID == id && r.Status == Received && r.DeliveryID == delivery && delivery != "" {
				reserved = !r.AudioAttempted
				r.AudioAttempted = true
				return nil
			}
		}
		return ErrConflict
	})
	return reserved && err == nil, err
}

func (s *Store) Receipt(who Target, delivery, status string) (Item, error) {
	var result Item
	err := s.update(&who, func(d *ledger, now time.Time) error {
		if delivery == "" || status != Received && status != Played && status != Confirmed {
			return ErrConflict
		}
		for i := range d.Items {
			r := &d.Items[i]
			if r.DeliveryID != delivery {
				continue
			}
			switch {
			case status == r.Status:
			case r.Status == Claimed && status == Received:
				r.ReceivedAt = now
			case r.Status == Received && status == Played:
				r.PlayedAt, r.FinishedAt = now, now
			case r.Status == Played && status == Confirmed:
				r.FinishedAt = now
			default:
				return ErrConflict
			}
			r.Status = status
			result = *r
			return nil
		}
		return ErrConflict
	})
	if err != nil {
		return Item{}, err
	}
	return result, nil
}

func validToken(id string) bool {
	_, e := hex.DecodeString(id)
	return len(id) == 32 && e == nil
}

// Fail closed on inconsistent state instead of re-arming a previous delivery.
func (r Item) consistent() bool {
	if !validToken(r.ID) {
		return false
	}
	fired := !r.TriggeredAt.IsZero()
	if fired && r.TriggeredAt.Before(r.Due) {
		return false
	}
	claimed := !r.ClaimedAt.IsZero()
	received := !r.ReceivedAt.IsZero()
	played := !r.PlayedAt.IsZero()
	finished := !r.FinishedAt.IsZero()
	if r.AudioAttempted && !received {
		return false
	}
	if claimed && !validToken(r.DeliveryID) || !claimed && r.DeliveryID != "" {
		return false
	}
	switch r.Status {
	case Scheduled:
		return !fired && !claimed && !received && !played && !finished
	case Due:
		return fired && !claimed && !received && !played && !finished
	case Claimed:
		return fired && claimed && !received && !played && !finished
	case Received:
		return fired && claimed && received && !played && !finished
	case Played, Confirmed:
		return fired && claimed && received && played && finished
	case Missed:
		return fired && !claimed && !received && !played && finished
	case Unconfirmed:
		return fired && claimed && !played && finished
	case Canceled:
		return !claimed && !received && !played && finished
	}
	return false
}
