package realtimelive

import (
	"encoding/binary"
	"errors"
	"net/http"
	"time"

	"familyrobot/internal/realtimeaudio"
	"familyrobot/internal/realtimestate"
	"github.com/gorilla/websocket"
)

const tabletClient = "wechat_tablet"

// TabletHandler is mounted only on the existing private Unix listener.
// Management consumes the public ticket and constructs the internal request.
// A fresh device ID is assigned on each new binding, even for the same family.
func (s *Server) TabletHandler(authorized func(string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Tablet-ID")
		if r.Method != "GET" || r.URL.Path != "/tablet/live" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" ||
			len(r.Header.Values("X-Tablet-ID")) != 1 || len(r.Header.Values("Origin")) != 0 || len(r.Header.Values("Authorization")) != 0 ||
			!diagnosticDevicePattern.MatchString(id) || !websocket.IsWebSocketUpgrade(r) || authorized == nil || !authorized(id) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if s.initErr != nil || s.cfg.MemoryOnly {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		s.mu.Lock()
		lease := s.reserveLocked(id)
		s.mu.Unlock()
		if lease == nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		defer s.releaseLease(lease)
		ws, err := (&websocket.Upgrader{HandshakeTimeout: 5 * time.Second}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		if !s.attachLease(lease, ws) || !authorized(id) {
			return
		}
		dir, err := s.sessionDirectory(Ownership{DeviceID: id, ClientType: tabletClient})
		if err != nil {
			return
		}
		session := s.newSession(ws, dir)
		defer session.cancel()
		if session.ownerErr != nil || session.rec.owner.ClientType != tabletClient || session.rec.owner.DeviceID != id {
			return
		}
		session.wire = &tabletWire{ws: ws}
		// Also close on out-of-band config changes and loss of access to the
		// authority file. Management can terminate its proxy immediately on revoke.
		session.spawn(func() {
			tick := time.NewTicker(time.Second)
			defer tick.Stop()
			for {
				select {
				case <-session.ctx.Done():
					return
				case <-tick.C:
					if !authorized(id) {
						session.failReason("tablet_access_revoked")
						return
					}
				}
			}
		})
		s.runDevice(session)
	})
}

// PCM is mono signed 16-bit little endian. Sequence numbers are zero based,
// per connection upstream and per response downstream. Headers are big endian.
type tabletWire struct {
	ws            *websocket.Conn
	input, output uint32
	turn          int64
}

var errTabletFrame = errors.New("invalid_tablet_frame")

func (w *tabletWire) decodeAudio(b []byte, _ *realtimeaudio.Codec) ([]byte, error) {
	if len(b) != 644 || binary.BigEndian.Uint32(b) != w.input {
		return nil, errTabletFrame
	}
	w.input++
	return b[4:], nil
}
func (w *tabletWire) sendAudio(id int64, pcm []byte) error {
	if id < 1 || id > 1<<32-1 || len(pcm) != 2880 {
		return errTabletFrame
	}
	if id != w.turn {
		w.turn, w.output = id, 0
	}
	b := make([]byte, 2888)
	binary.BigEndian.PutUint32(b, uint32(id))
	binary.BigEndian.PutUint32(b[4:], w.output)
	copy(b[8:], pcm)
	w.output++
	return w.ws.WriteMessage(websocket.BinaryMessage, b)
}
func (w *tabletWire) sendEvent(e map[string]any) error {
	// Expose neither provider metadata nor an unplayed generated transcript.
	out := map[string]any{"type": e["type"], "session_id": e["session_id"]}
	switch e["type"] {
	case "ready":
		if e["reminders"] == true {
			out["reminders"] = true
		}
		if e["homework"] == true {
			out["homework"] = true
		}
		out["input_rate"], out["output_rate"], out["packet_samples"] = 16000, 24000, 1440
	case "status":
		out["code"] = e["code"]
	case "begin", "end":
		out["id"] = e["id"]
	case "drain":
		out["id"], out["sent"] = e["id"], e["sent"]
	default:
		return errTabletFrame
	}
	return w.ws.WriteJSON(out)
}
func (w *tabletWire) control(b []byte) (map[string]any, error) {
	if rejectDuplicateJSON(string(b)) != nil {
		return nil, errTabletFrame
	}
	e, err := decodeObject(b)
	if err != nil {
		return nil, errTabletFrame
	}
	if ((e["type"] == "stop" || e["type"] == "reminder_ready") && len(e) == 2) || (e["type"] == "receipt" && len(e) == 7 && e["terminal"] != nil) {
		return e, nil
	}
	return nil, errTabletFrame
}
func (w *tabletWire) normalizeReceipt(t *realtimestate.Turn, e map[string]any) (map[string]any, error) {
	if t.PlaybackFinal && !(e["terminal"] == "drained" && t.DrainTarget != nil && !closed(t.DrainDone)) {
		return nil, errTabletFrame
	}
	return e, nil
}
