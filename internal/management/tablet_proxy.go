package management

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"familyrobot/internal/realtimelive"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/gorilla/websocket"
)

func (s *Server) tabletLive(w http.ResponseWriter, r *http.Request, ticket string) {
	key := r.Header.Get("Sec-WebSocket-Key")
	decoded, e := base64.StdEncoding.DecodeString(key)
	if !websocket.IsWebSocketUpgrade(r) || r.ContentLength != 0 || len(r.TransferEncoding) != 0 ||
		len(r.Header.Values("Sec-WebSocket-Key")) != 1 || e != nil || len(decoded) != 16 ||
		len(r.Header.Values("Sec-WebSocket-Version")) != 1 || r.Header.Get("Sec-WebSocket-Version") != "13" {
		sourceError(w, ErrInvalid)
		return
	}

	// Register in the same critical section as ticket consumption. A revoke
	// either reaches this call, or the fresh authorization below rejects it.
	hash := sha256.Sum256([]byte(ticket))
	s.mu.Lock()
	t, ok := s.tabletTickets[hash]
	delete(s.tabletTickets, hash)
	if !ok || !s.now().Before(t.expires) {
		s.mu.Unlock()
		onboardingError(w, errAuthentication)
		return
	}
	ctx, done := s.trackTabletLocked(r.Context(), t.id)
	s.mu.Unlock()
	defer done()
	if !NewTabletGuard(s.opts.ConfigPath)(t.id) {
		onboardingError(w, errAuthentication)
		return
	}
	socket := s.opts.MemoryControlSocket
	if realtimelive.ValidateMemoryControlSocket(socket) != nil {
		sourceError(w, ErrSource)
		return
	}

	transport := tabletTransport(socket, r.URL.Path)
	defer transport.CloseIdleConnections()
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(p *httputil.ProxyRequest) {
			// Build a new request so no client-controlled address, identity,
			// bearer, cookie, protocol extension, or trailer crosses the socket.
			p.Out = (&http.Request{
				Method: "GET",
				URL:    &url.URL{Scheme: "http", Host: "voice-control", Path: "/tablet/live"},
				Header: http.Header{
					"Connection":            {"Upgrade"},
					"Upgrade":               {"websocket"},
					"Sec-Websocket-Key":     {key},
					"Sec-Websocket-Version": {"13"},
					"X-Tablet-Id":           {t.id},
				},
			}).WithContext(p.Out.Context())
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			sourceError(w, ErrSource)
		},
	}
	proxy.ServeHTTP(w, r.WithContext(ctx))
}

// Both voice and photo requests are interrupted by the same revoke operation.
// The caller registers under s.mu and rechecks the binding before dispatch.
func (s *Server) trackTabletLocked(parent context.Context, id string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	call := &tabletCall{id, cancel}
	if s.tabletCalls == nil {
		s.tabletCalls = make(map[*tabletCall]struct{})
	}
	s.tabletCalls[call] = struct{}{}
	return ctx, func() {
		cancel()
		s.mu.Lock()
		delete(s.tabletCalls, call)
		s.mu.Unlock()
	}
}
func tabletTransport(socket, path string) *http.Transport {
	wait := 5 * time.Second
	if path == tabletReminders+"/audio" {
		// Allow the 10s synthesis budget while keeping room for the
		// response body under management's 15s write deadline.
		wait = 12 * time.Second
	}
	return &http.Transport{
		ResponseHeaderTimeout: wait,
		DisableCompression:    true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socket)
		},
	}
}
