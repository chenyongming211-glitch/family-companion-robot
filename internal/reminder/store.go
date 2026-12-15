// Package reminder owns a single authorized terminal's one-time reminders.
// It has no chat, microphone, model or network dependency.
package reminder

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"familyrobot/internal/recordstore"
)

const (
	ledgerKey     = "one-time-reminders"
	maxItems      = 128
	historyWindow = 7 * 24 * time.Hour
)

var (
	ErrInvalid     = errors.New("invalid_reminder")
	ErrConflict    = errors.New("stale_reminder")
	ErrForbidden   = errors.New("reminder_forbidden")
	ErrUnavailable = errors.New("reminder_unavailable")
	ErrFull        = errors.New("reminder_limit")
)

// Target comes from authenticated session ownership, never model output.
// A fresh binding must have a different Device even for the same family.
type Target struct{ Owner, Device string }
type Request struct {
	Key       string
	Recipient string
	Text      string
	Zone      string
	Due       time.Time
}
type Item struct {
	Request
	AudioAttempted                                           bool `json:",omitempty"`
	ID, Status, DeliveryID                                   string
	TriggeredAt, ClaimedAt, ReceivedAt, PlayedAt, FinishedAt time.Time
}

// Keep only a key hash for a long-range cancellation once the visible
// history expires. Otherwise a delayed retry can arm the same request.
type withdrawn struct {
	KeyHash [32]byte
	Until   time.Time
}
type ledger struct {
	Retired []withdrawn
	Target  Target
	Items   []Item
}

type Store struct {
	mu             sync.Mutex
	records        *recordstore.Store
	resolve        func() (Target, error)
	data           ledger
	stop, done     chan struct{}
	closed, failed bool
}

func textOK(v string, max int) bool {
	return len(v) <= max && utf8.ValidString(v) && strings.TrimSpace(v) != "" && strings.IndexFunc(v, unicode.IsControl) < 0
}
func (t Target) valid() bool { return textOK(t.Owner, 128) && textOK(t.Device, 128) }
func (r Request) valid() bool {
	return textOK(r.Key, 128) && textOK(r.Recipient, 96) && textOK(r.Text, 512) && r.Zone == "Asia/Shanghai" && !r.Due.IsZero() && r.Due.Year() <= 9999
}
func token() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func decode(raw []byte) (ledger, error) {
	var d ledger
	if json.Unmarshal(raw, &d) != nil || !d.Target.valid() || d.Items == nil || len(d.Items)+len(d.Retired) > maxItems {
		return ledger{}, recordstore.ErrCorrupt
	}
	keys, ids := map[[32]byte]bool{}, map[string]bool{}
	for _, r := range d.Retired {
		if r.Until.IsZero() || keys[r.KeyHash] {
			return ledger{}, recordstore.ErrCorrupt
		}
		keys[r.KeyHash] = true
	}
	active := false
	for _, r := range d.Items {
		hash := sha256.Sum256([]byte(r.Key))
		if !r.valid() || keys[hash] || ids[r.ID] || !r.consistent() || r.DeliveryID != "" && ids[r.DeliveryID] || r.DeliveryID == r.ID || active && r.inFlight() {
			return ledger{}, recordstore.ErrCorrupt
		}
		keys[hash], ids[r.ID] = true, true
		if r.DeliveryID != "" {
			ids[r.DeliveryID] = true
		}
		active = active || r.inFlight()
	}
	return d, nil
}

// Open starts an independent clock. A confirmed unbind resolves to zero.
// A resolver error denies access without erasing the previous binding.
func Open(dir string, resolve func() (Target, error)) (*Store, error) {
	if resolve == nil {
		return nil, ErrInvalid
	}
	// Age out terminal entries individually. A pending reminder must never
	// disappear because its containing snapshot hasn't been edited recently.
	records, err := recordstore.Open(recordstore.Options{Directory: dir, Retention: time.Duration(1<<63 - 1)})
	if err != nil {
		return nil, err
	}
	s := &Store{records: records, resolve: resolve, stop: make(chan struct{}), done: make(chan struct{})}
	snap, err := records.Load(context.Background(), ledgerKey)
	if err == nil {
		s.data, err = decode(snap.Data)
	} else if errors.Is(err, recordstore.ErrNotFound) {
		err = nil
	}
	if err == nil {
		err = s.update(nil, nil)
	}
	if err != nil {
		records.Close(context.Background())
		return nil, err
	}
	go s.run()
	return s, nil
}
func (s *Store) Close() error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.stop)
	}
	s.mu.Unlock()
	<-s.done
	return s.records.Close(context.Background())
}

// Admission, delivery and receipts share one order. Never publish an
// uncommitted change. A failed directory sync can follow a successful rename,
// so block further use until reopen instead of reissuing an uncertain claim.
func (s *Store) update(who *Target, edit func(*ledger, time.Time) error) error {
	return s.updateIf(who, nil, edit)
}
func (s *Store) updateIf(who *Target, current func() bool, edit func(*ledger, time.Time) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.failed {
		return ErrUnavailable
	}
	if who == nil && len(s.data.Items) == 0 && len(s.data.Retired) == 0 {
		return nil
	}
	active, err := s.resolve()
	if err != nil || active != (Target{}) && !active.valid() {
		return ErrUnavailable
	}
	next := s.data
	if next.Target != active {
		next = ledger{Target: active}
	}
	// The session check may wait for file I/O. Use the clock only after
	// authorization, including when advancing cancellation deadlines.
	authorized := who != nil && active.valid() && *who == active && (current == nil || current())
	now := time.Now().UTC()
	next.Items = slices.Clone(next.Items)
	next.Retired = slices.Clone(next.Retired)
	next.advance(now)
	if who != nil {
		if !authorized {
			err = ErrForbidden
		} else {
			err = edit(&next, now)
		}
	}
	if next.Target == s.data.Target && slices.Equal(next.Items, s.data.Items) && slices.Equal(next.Retired, s.data.Retired) {
		return err
	}
	if len(next.Items) == 0 && len(next.Retired) == 0 {
		e := s.records.Clear(context.Background(), ledgerKey)
		if e != nil && !errors.Is(e, recordstore.ErrNotFound) {
			s.failed = true
			return ErrUnavailable
		}
	} else {
		raw, e := json.Marshal(next)
		if e != nil {
			return ErrInvalid
		}
		ack, e := s.records.Save(ledgerKey, recordstore.Snapshot{Version: 1, UpdatedAt: now, Data: raw})
		if e != nil {
			return ErrUnavailable
		}
		if e, ok := <-ack; !ok || e != nil {
			s.failed = true
			return ErrUnavailable
		}
	}
	s.data = next
	// A disk flush can outlast a binding. Recheck before disclosing a
	// newly persisted delivery or acknowledging any other changed state.
	if who != nil && err == nil {
		latest, e := s.resolve()
		if e != nil {
			return ErrUnavailable
		}
		if latest != active {
			return ErrForbidden
		}
	}
	return err
}

func (s *Store) Schedule(who Target, req Request) (Item, error) {
	return s.ScheduleIf(who, req, nil)
}

// ScheduleIf checks a session-bound confirmation after any wait for the
// store and its authority lookup. The guard must not reenter this store.
func (s *Store) ScheduleIf(who Target, req Request, current func() bool) (Item, error) {
	var result Item
	err := s.updateIf(&who, current, func(d *ledger, now time.Time) error {
		req.Due = req.Due.UTC()
		if !req.valid() {
			return ErrInvalid
		}
		for _, r := range d.Items {
			if r.Key == req.Key {
				if r.Request != req {
					return ErrConflict
				}
				result = r
				return nil
			}
		}
		if !req.Due.After(now) {
			return ErrInvalid
		}
		hash := sha256.Sum256([]byte(req.Key))
		for _, r := range d.Retired {
			if r.KeyHash == hash {
				return ErrConflict
			}
		}
		if len(d.Items)+len(d.Retired) >= maxItems {
			return ErrFull
		}
		result = Item{Request: req, ID: token(), Status: Scheduled}
		d.Items = append(d.Items, result)
		return nil
	})
	if err != nil {
		return Item{}, err
	}
	return result, nil
}

func (s *Store) List(who Target) ([]Item, error) {
	var result []Item
	err := s.update(&who, func(d *ledger, now time.Time) error { result = slices.Clone(d.Items); return nil })
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) Cancel(who Target, id string) (Item, error) {
	return s.CancelIf(who, id, nil)
}

// CancelIf follows the same admission rule as ScheduleIf.
func (s *Store) CancelIf(who Target, id string, current func() bool) (Item, error) {
	var result Item
	err := s.updateIf(&who, current, func(d *ledger, now time.Time) error {
		for i := range d.Items {
			r := &d.Items[i]
			if r.ID != id {
				continue
			}
			switch r.Status {
			case Scheduled, Due:
				r.Status, r.FinishedAt = Canceled, now
			case Canceled:
			default:
				return ErrConflict
			}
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
