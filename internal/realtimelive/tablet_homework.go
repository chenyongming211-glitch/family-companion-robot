package realtimelive

import (
	"log"
	"net/http"
	"time"

	"familyrobot/internal/homework"
)

// TabletHomeworkHandler belongs exclusively to the private control socket.
// Management authenticates the credential. Voice independently checks the
// binding and the ready session, including after a slow upload.
func (s *Server) TabletHomeworkHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.TabletHomework == nil || s.tabletHomework == nil || (r.URL.Path != "/tablet/homework" && r.URL.Path != "/tablet/homework/cancel") {
			http.NotFound(w, r)
			return
		}
		s.serveHomework(w, r, s.tabletHomework)
	})
}

func (s *Server) tabletHomeworkSession(r *http.Request) (*Session, homework.Scope) {
	if r.URL.IsAbs() || r.URL.Host != "" || r.URL.User != nil || len(r.Trailer) > 0 ||
		len(r.Header.Values("X-Tablet-ID")) != 1 || len(r.Header.Values("X-Session-ID")) != 1 {
		return nil, homework.Scope{}
	}
	for key := range r.Header {
		switch key {
		case "X-Tablet-Id", "X-Session-Id", "X-Homework-Base", "X-Homework-Task", "X-Homework-Request", "Content-Type",
			"Content-Length", "Expect", "User-Agent", "Accept-Encoding", "Connection":
		default:
			return nil, homework.Scope{}
		}
	}
	id := r.Header.Get("X-Tablet-ID")
	session := s.activeHomeworkSession(id, r.Header.Get("X-Session-ID"))
	if session == nil || session.rec.owner.ClientType != tabletClient || !session.homeworkActive() {
		return nil, homework.Scope{}
	}
	return session, session.tabletScope
}

func (h *homeworkService) authorized(scope homework.Scope) bool {
	if h.resolve == nil {
		return true
	}
	current, err := h.resolve()
	return err == nil && current == scope && current.Device != ""
}

// Caller holds h.mu. Resolve inside the lock, so a delayed cleanup cannot
// erase an already admitted replacement. Retry failed reads and clears.
func (h *homeworkService) refreshTabletLocked() bool {
	current, err := h.resolve()
	if err != nil {
		return false
	}
	if h.binding != nil && *h.binding == current {
		return true
	}
	if h.cancel != nil {
		h.cancel()
	}
	h.pending.Store(nil)
	h.stops.Add(1)
	h.binding = nil
	if err := h.store.ClearExcept(current); err != nil {
		log.Print("tablet_homework_cleanup_failed")
		return false
	}
	h.binding = &current
	return true
}

// The provider worker may block, and there may be no connected client.
func (h *homeworkService) watchTablet() {
	defer h.speech.Done()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-tick.C:
			h.mu.Lock()
			h.refreshTabletLocked()
			h.mu.Unlock()
		}
	}
}
