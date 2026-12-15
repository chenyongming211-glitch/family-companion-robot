package management

import (
	"familyrobot/internal/reminder"
	"net/http"
)

const tabletReminders = "/api/tablet/reminders"

func tabletReminderPath(path string) bool {
	switch path {
	case tabletReminders, tabletReminders + "/claim", tabletReminders + "/cancel", tabletReminders + "/receipt", tabletReminders + "/audio":
		return true
	}
	return false
}

// Reminders work with the microphone off. No chat ticket, session ID,
// client-supplied device ID or arbitrary request body crosses the socket.
func (s *Server) tabletReminder(w http.ResponseWriter, r *http.Request, id string) {
	if id == "" {
		onboardingError(w, errAuthentication)
		return
	}
	list := r.URL.Path == tabletReminders
	if list && r.Method != "GET" || !list && r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(r.Trailer) != 0 {
		sourceError(w, ErrInvalid)
		return
	}
	header := http.Header{}
	header.Set("X-Tablet-ID", id)
	copyID := func(name string) bool {
		values := r.Header.Values(name)
		if len(values) != 1 || !recordSessionID.MatchString(values[0]) {
			return false
		}
		header.Set(name, values[0])
		return true
	}
	switch r.URL.Path {
	case tabletReminders + "/audio":
		if !copyID("X-Reminder-ID") || len(r.Header.Values("X-Reminder-Delivery")) > 0 && !copyID("X-Reminder-Delivery") {
			sourceError(w, ErrInvalid)
			return
		}
		s.forwardTablet(w, r, id, header, nil, 2<<20)
		return
	case tabletReminders + "/cancel":
		if !copyID("X-Reminder-ID") {
			sourceError(w, ErrInvalid)
			return
		}
	case tabletReminders + "/receipt":
		status := r.Header.Get("X-Reminder-Receipt")
		if !copyID("X-Reminder-Delivery") || len(r.Header.Values("X-Reminder-Receipt")) != 1 || status != reminder.Received && status != reminder.Played && status != reminder.Confirmed {
			sourceError(w, ErrInvalid)
			return
		}
		header.Set("X-Reminder-Receipt", status)
	}
	s.forwardTablet(w, r, id, header, nil, 1<<20)
}
