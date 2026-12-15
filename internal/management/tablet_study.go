package management

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"familyrobot/internal/homework"
	"familyrobot/internal/realtimelive"
)

const tabletStudyPath = "/api/tablet/homework"

// A tablet credential proves the binding. Only the private voice service
// can match this session ID to its live lease and the selected family.
func (s *Server) tabletStudy(w http.ResponseWriter, r *http.Request, id string) {
	if id == "" {
		onboardingError(w, errAuthentication)
		return
	}
	cancelPath := r.URL.Path == tabletStudyPath+"/cancel"
	if r.Method != "POST" && (cancelPath || (r.Method != "GET" && r.Method != "DELETE")) {
		w.WriteHeader(405)
		return
	}
	session := r.Header.Get("X-Session-ID")
	if len(r.Header.Values("X-Session-ID")) != 1 || !recordSessionID.MatchString(session) {
		sourceError(w, ErrInvalid)
		return
	}
	upload := r.Method == "POST" && !cancelPath
	if (!upload && r.ContentLength != 0) || (upload && r.ContentLength <= 0) || len(r.TransferEncoding) != 0 {
		sourceError(w, ErrInvalid)
		return
	}
	// Construct the request from scratch. Do not forward identity, credentials,
	// cookies, forwarding headers or the client's URL.
	header := http.Header{}
	header.Set("X-Tablet-ID", id)
	header.Set("X-Session-ID", session)
	for _, key := range []string{"X-Homework-Base", "X-Homework-Task", "X-Homework-Request"} {
		values := r.Header.Values(key)
		if len(values) == 0 {
			continue
		}
		if len(values) != 1 || len(values[0]) > 2048 || values[0] == "" {
			sourceError(w, ErrInvalid)
			return
		}
		header.Set(key, values[0])
	}
	var body io.Reader
	if upload {
		if r.ContentLength > homework.MaxPhotoBytes {
			w.WriteHeader(413)
			return
		}
		if len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "image/jpeg" || len(r.Header.Values("Content-Encoding")) != 0 {
			w.WriteHeader(415)
			return
		}
		header.Set("Content-Type", "image/jpeg")
		header.Set("Expect", "100-continue")
		body = r.Body
	}
	s.forwardTablet(w, r, id, header, body, 32<<10)
}

func (s *Server) forwardTablet(w http.ResponseWriter, r *http.Request, id string, header http.Header, body io.Reader, limit int64) {
	s.mu.Lock()
	tracked, done := s.trackTabletLocked(r.Context(), id)
	s.mu.Unlock()
	defer done()
	authorized := NewTabletGuard(s.opts.ConfigPath)
	if !authorized(id) {
		onboardingError(w, errAuthentication)
		return
	}
	socket := s.opts.MemoryControlSocket
	if realtimelive.ValidateMemoryControlSocket(socket) != nil {
		sourceError(w, ErrSource)
		return
	}
	ctx, cancel := context.WithTimeout(tracked, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.Method, "http://voice-control"+strings.TrimPrefix(r.URL.Path, "/api"), body)
	if err != nil {
		sourceError(w, ErrInvalid)
		return
	}
	req.Header = header
	req.ContentLength = r.ContentLength
	transport := tabletTransport(socket, r.URL.Path)
	// Wait for the private listener to check the session, family and decode
	// slot before consuming any JPEG bytes. Never retry or follow redirects.
	transport.ExpectContinueTimeout = 30 * time.Second
	defer transport.CloseIdleConnections()
	res, err := transport.RoundTrip(req)
	if err != nil {
		sourceError(w, ErrSource)
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		if res.StatusCode >= 400 && res.StatusCode < 500 {
			w.WriteHeader(res.StatusCode)
		} else {
			sourceError(w, ErrSource)
		}
		return
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(data)) > limit || !json.Valid(data) {
		sourceError(w, ErrSource)
		return
	}
	if ctx.Err() != nil || !authorized(id) {
		onboardingError(w, errAuthentication)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(data)
}
