package realtimelive

import (
	"errors"
	"net/http"
	"path/filepath"
	"strings"

	"familyrobot/internal/reminder"
)

func (s *Server) openReminders() error {
	cfg := s.cfg
	if cfg.ReminderDevice == "" && cfg.TabletReminders == nil {
		return nil
	}
	if cfg.MemoryOnly {
		return reminder.ErrInvalid
	}
	if cfg.ReminderDevice != "" {
		if !s.devices.RegisteredNativeMac(cfg.ReminderDevice) {
			return reminder.ErrForbidden
		}
		mac, err := reminder.Open(filepath.Join(s.root, ".reminder-mac"), func() (reminder.Target, error) {
			return reminder.Target{Owner: "mac_native", Device: cfg.ReminderDevice}, nil
		})
		if err != nil {
			return err
		}
		s.macReminders = mac
	}
	if cfg.TabletReminders != nil {
		tablet, err := reminder.Open(filepath.Join(s.root, ".reminder-tablet"), cfg.TabletReminders)
		if err != nil {
			if s.macReminders != nil {
				s.macReminders.Close()
			}
			return err
		}
		s.tabletReminders = tablet
	}
	return nil
}

// The owner is supplied by the authenticated transport, not the model.
// Each operation checks the current binding again inside the store.
func (s *Server) remindersFor(o Ownership) (*reminder.Store, reminder.Target) {
	if o.DeviceID != "" && s.initErr == nil {
		switch o.ClientType {
		case "mac_native":
			if s.macReminders != nil && o.DeviceID == s.cfg.ReminderDevice {
				return s.macReminders, reminder.Target{Owner: o.ClientType, Device: o.DeviceID}
			}
		case tabletClient:
			if s.tabletReminders != nil {
				current, err := s.cfg.TabletReminders()
				if err == nil && current.Device == o.DeviceID {
					return s.tabletReminders, current
				}
			}
		}
	}
	return nil, reminder.Target{}
}

func (s *Server) attachReminderSession(session *Session) {
	if session.ownerErr != nil || session.ws == nil || s.macReminders == nil && s.tabletReminders == nil {
		return
	}
	store, who := s.remindersFor(session.rec.owner)
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.leases[session.rec.owner.DeviceID]; l != nil && l.conn == session.ws && !l.revoked {
		l.reminderSession = session
		if store != nil && session.voiceRoute == "C" && session.product != nil {
			session.reminders = &voiceReminders{store: store, who: who, allowed: func() bool {
				_, active := s.remindersFor(session.rec.owner)
				if active != who {
					return false
				}
				s.mu.Lock()
				defer s.mu.Unlock()
				return !s.stopping && !l.revoked && s.leases[who.Device] == l && l.reminderSession == session && session.ctx.Err() == nil
			}}
		}
	}
}

// Foreground pickup remains available with the microphone off. Never
// start a competing prompt during admission, speech, or an outstanding drain.
func (s *Server) reminderBusy(id string) bool {
	if !s.mu.TryLock() {
		return true
	}
	defer s.mu.Unlock()
	if s.stopping {
		return true
	}
	l := s.leases[id]
	if l == nil {
		return false
	}
	session := l.reminderSession
	if session == nil || l.revoked || !session.mu.TryLock() {
		return true
	}
	defer session.mu.Unlock()
	if session.ctx.Err() != nil || session.activeOutputLocked() || session.lastInput != nil {
		return true
	}
	for _, rt := range session.history {
		if rt.turn.DrainTarget != nil && !closed(rt.turn.DrainDone) {
			return true
		}
	}
	return false
}

func (s *Server) macReminderRequest(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(r.Header.Values("Authorization")) != 1 || len(r.Header.Values("X-Device-ID")) != 1 || len(r.Header.Values("X-Tablet-ID")) != 0 {
		w.WriteHeader(403)
		return
	}
	d, e := s.devices.Authenticate(r.Header.Get("X-Device-ID"), token)
	if e != nil || d.ClientType != "mac_native" {
		w.WriteHeader(403)
		return
	}
	s.serveReminders(w, r, Ownership{DeviceID: d.ID, ClientType: d.ClientType}, r.URL.Path)
}

// TabletReminderHandler belongs only on the private Unix listener.
func (s *Server) TabletReminderHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.tabletReminders == nil {
			w.WriteHeader(404)
			return
		}
		switch r.URL.Path {
		case "/tablet/reminders", "/tablet/reminders/claim", "/tablet/reminders/receipt", "/tablet/reminders/cancel", "/tablet/reminders/audio":
		default:
			w.WriteHeader(404)
			return
		}
		if len(r.Header.Values("X-Tablet-ID")) != 1 || len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values("X-Device-ID")) != 0 {
			w.WriteHeader(403)
			return
		}
		s.serveReminders(w, r, Ownership{DeviceID: r.Header.Get("X-Tablet-ID"), ClientType: tabletClient}, strings.TrimPrefix(r.URL.Path, "/tablet"))
	})
}

func reminderView(r reminder.Item) map[string]any {
	out := map[string]any{"id": r.ID, "status": r.Status, "due": r.Due, "zone": r.Zone, "text": r.Text, "recipient": r.Recipient}
	if !r.ReceivedAt.IsZero() {
		out["received_at"] = r.ReceivedAt
	}
	if !r.PlayedAt.IsZero() {
		out["played_at"] = r.PlayedAt
	}
	return out
}
func (s *Server) serveReminders(w http.ResponseWriter, r *http.Request, o Ownership, path string) {
	w.Header().Set("Cache-Control", "no-store")
	if len(r.Header.Values("Origin")) != 0 || r.URL.IsAbs() || r.URL.Host != "" || r.URL.User != nil {
		w.WriteHeader(403)
		return
	}
	if r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(r.Trailer) != 0 {
		w.WriteHeader(400)
		return
	}
	if path == "/reminders" && r.Method != "GET" || path != "/reminders" && r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	store, who := s.remindersFor(o)
	if store == nil {
		w.WriteHeader(403)
		return
	}
	single := func(name string) string {
		if len(r.Header.Values(name)) == 1 {
			return r.Header.Get(name)
		}
		return ""
	}
	var err error
	var item reminder.Item
	var out any
	switch path {
	case "/reminders":
		var rows []reminder.Item
		rows, err = store.List(who)
		items := make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			items = append(items, reminderView(row))
		}
		out = map[string]any{"items": items}
	case "/reminders/claim":
		item, err = store.Claim(who, func() bool { return !s.reminderBusy(who.Device) })
		if item.ID == "" {
			out = map[string]string{"status": "empty"}
		} else {
			claim := reminderView(item)
			claim["delivery_id"] = item.DeliveryID
			out = claim
		}
	case "/reminders/audio":
		if o.ClientType != tabletClient || len(r.Header.Values("X-Reminder-ID")) != 1 || len(r.Header.Values("X-Reminder-Delivery")) > 1 {
			w.WriteHeader(400)
			return
		}
		s.tabletReminderAudio(w, r, who, single("X-Reminder-ID"), single("X-Reminder-Delivery"))
		return
	case "/reminders/cancel":
		item, err = store.Cancel(who, single("X-Reminder-ID"))
		out = map[string]string{"status": item.Status}
	case "/reminders/receipt":
		item, err = store.Receipt(who, single("X-Reminder-Delivery"), single("X-Reminder-Receipt"))
		out = map[string]string{"status": item.Status}
	default:
		w.WriteHeader(404)
		return
	}
	switch {
	case err == nil:
		respond(w, 200, out)
	case errors.Is(err, reminder.ErrForbidden):
		w.WriteHeader(403)
	case errors.Is(err, reminder.ErrConflict):
		w.WriteHeader(409)
	default:
		w.WriteHeader(503)
	}
}
