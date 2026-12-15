package realtimelive

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"familyrobot/internal/reminder"
	"familyrobot/internal/voicecompare"
)

// Only one configured tablet. Keep opaque admission data, never audio or text.
type reminderAudioGate struct {
	mu          sync.Mutex
	replayAfter time.Time
}

func (s *Server) reminderAudioItem(who reminder.Target, id, delivery string) (reminder.Item, error) {
	rows, err := s.tabletReminders.List(who)
	if err != nil {
		return reminder.Item{}, err
	}
	for _, row := range rows {
		if row.ID != id || row.Recipient != "self" {
			continue
		}
		switch row.Status {
		case reminder.Received:
			if delivery != "" && row.DeliveryID == delivery {
				return row, nil
			}
		case reminder.Missed, reminder.Unconfirmed, reminder.Played, reminder.Confirmed:
			if delivery == "" {
				return row, nil
			}
		}
	}
	return reminder.Item{}, reminder.ErrConflict
}

// Only read the stored text of an eligible reminder. No prompt, caller text,
// provider token or audio file crosses the management API.
func (s *Server) tabletReminderAudio(w http.ResponseWriter, r *http.Request, who reminder.Target, id, delivery string) {
	gate := &s.tabletAudio
	if !gate.mu.TryLock() {
		w.WriteHeader(429)
		return
	}
	defer gate.mu.Unlock()
	fail := func(err error) {
		switch {
		case errors.Is(err, reminder.ErrConflict):
			w.WriteHeader(409)
		case errors.Is(err, reminder.ErrForbidden):
			w.WriteHeader(403)
		default:
			w.WriteHeader(503)
		}
	}
	row, err := s.reminderAudioItem(who, id, delivery)
	if err != nil {
		fail(err)
		return
	}
	if delivery != "" {
		reserved, err := s.tabletReminders.ReserveAudio(who, id, delivery)
		if err != nil {
			fail(err)
			return
		}
		if !reserved {
			w.WriteHeader(429)
			return
		}
	} else {
		if time.Now().Before(gate.replayAfter) {
			w.WriteHeader(429)
			return
		}
		gate.replayAfter = time.Now().Add(10 * time.Second)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	check := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_, err := s.reminderAudioItem(who, id, delivery)
		return err
	}
	var audit *intent
	c := voicecompare.Client{Key: s.cfg.Key, InferenceURL: s.cfg.ASRURL, Voice: voiceRouteTTSVoice, TTSModel: voiceRouteTTSModel, BeforeSubmit: check}
	c.BeforeCall = func(_ string, _ float64) error {
		if err := check(); err != nil {
			return err
		}
		var err error
		audit, err = newIntent(s.root, "tablet-reminder-tts", s.cfg.Synthetic)
		return err
	}
	c.AfterCall = func(_ string, usage map[string]any, callErr error) error {
		state := "completed"
		if callErr != nil {
			state = "failed_or_unknown"
		}
		fields := map[string]any{"state": state, "model": voiceRouteTTSModel}
		if characters, ok := usage["characters"].(float64); ok {
			fields["characters"] = characters
		}
		return audit.update(fields)
	}
	result, err := c.Run(ctx, "tts", "", nil, row.Text)
	if e := check(); e != nil {
		fail(e)
		return
	}
	if err != nil || len(result.PCM) == 0 {
		w.WriteHeader(503)
		return
	}
	respond(w, 200, map[string]any{"id": row.ID, "rate": 24000, "pcm": result.PCM})
}
