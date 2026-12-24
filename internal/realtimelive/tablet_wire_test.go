package realtimelive

import (
	"bytes"
	"encoding/binary"
	"errors"
	"familyrobot/internal/realtimestate"
	"github.com/gorilla/websocket"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const tabletFixtureID = "dev_0aaabbbbccccddddeeeeffff12345678"

func TestTabletAdmission(t *testing.T) {
	c := newHomeworkClient(t)
	var allowed atomic.Bool
	guard := func(id string) bool { return allowed.Load() && id == tabletFixtureID }
	h := httptest.NewServer(c.app.TabletHandler(guard))
	defer h.Close()
	c.app.cfg.VoiceRouteForDevice = func(id string) (string, error) { return "", errors.New("not hardware") }
	dial := func(url string, header http.Header, want int) *websocket.Conn {
		t.Helper()
		ws, res, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(url, "http"), header)
		if res == nil || res.StatusCode != want || (err == nil) != (want == 101) {
			if ws != nil {
				ws.Close()
			}
			t.Fatalf("tablet upgrade expected %d, got %v %v", want, res, err)
		}
		if ws != nil {
			ws.SetReadDeadline(time.Now().Add(6 * time.Second))
			t.Cleanup(func() { ws.Close() })
		}
		return ws
	}
	headers := http.Header{"X-Tablet-Id": {tabletFixtureID}}
	live := h.URL + "/tablet/live"
	dial(live, headers, 403)
	allowed.Store(true)
	dial(c.server.URL+"/tablet/live", headers, 404)
	dial(live+"?ticket=bad", headers, 403)
	dial(live, http.Header{"X-Tablet-Id": {tabletFixtureID}, "Origin": {"https://invalid.invalid"}}, 403)
	dial(live, http.Header{"X-Tablet-Id": {tabletFixtureID, tabletFixtureID}}, 403)
	dial(live, http.Header{"X-Tablet-Id": {tabletFixtureID}, "Authorization": {"Bearer demo"}}, 403)
	ws := dial(live, headers, 101)
	var ready map[string]any
	if err := ws.ReadJSON(&ready); err != nil || ready["type"] != "ready" || ready["input_rate"] != float64(16000) || ready["output_rate"] != float64(24000) || ready["packet_samples"] != float64(1440) || ready["session_id"] == nil || ready["homework"] != nil {
		t.Fatalf("missing tablet ready %v %v", ready, err)
	}
	dial(live, headers, 409)
	done := singleActiveDone(c.app)
	if err := ws.WriteMessage(websocket.BinaryMessage, make([]byte, 644)); err != nil {
		t.Fatal(err)
	}
	allowed.Store(false)
	if _, _, err := ws.ReadMessage(); err == nil {
		t.Fatal("not revoked")
	} else if e, ok := err.(interface{ Timeout() bool }); ok && e.Timeout() {
		t.Fatal("revocation timed out")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("lease leaked")
	}
	allowed.Store(true)
	ws = dial(live, headers, 101)
	first := ready["session_id"]
	if ws.ReadJSON(&ready) != nil || ready["session_id"] == first {
		t.Fatal("stale session on reconnect")
	}
	if ws.WriteJSON(map[string]any{"type": "stop", "session_id": ready["session_id"]}) != nil {
		t.Fatal("stop failed")
	}
	if _, _, err := ws.ReadMessage(); err == nil {
		t.Fatal("expected close")
	} else if e, ok := err.(interface{ Timeout() bool }); ok && e.Timeout() {
		t.Fatal("stop timed out")
	}
}
func TestTabletPCMAndReceipts(t *testing.T) {
	w := &tabletWire{}
	b := make([]byte, 644)
	b[4] = 18
	b[643] = 6
	if _, e := w.decodeAudio(b[:643], nil); e == nil {
		t.Fatal("short pcm admitted")
	}
	if pcm, e := w.decodeAudio(b, nil); e != nil || !bytes.Equal(pcm, b[4:]) {
		t.Fatal("bad input frame")
	}
	if _, e := w.decodeAudio(b, nil); e == nil {
		t.Fatal("replay admitted")
	}
	binary.BigEndian.PutUint32(b, 2)
	if _, e := w.decodeAudio(b, nil); e == nil {
		t.Fatal("gap admitted")
	}
	binary.BigEndian.PutUint32(b, 1)
	if _, e := w.decodeAudio(b, nil); e != nil {
		t.Fatal("next frame rejected")
	}
	turn := realtimestate.NewTurn(3)
	turn.Sent = 2880
	turn.Generated = "示例"
	turn.Ended = true
	event := map[string]any{"id": 3, "basis": "wechat_audio_ended", "completed": 0, "accepted": 2880, "terminal": "progress"}
	if turn.Receipt(event) || turn.ReceiptWithBasis(event, "i2s_dma") {
		t.Fatal("cross terminal receipt")
	}
	apply := func() bool { return turn.ReceiptWithBasis(event, "wechat_audio_ended") }
	if !apply() || turn.Completed != 0 || turn.PlaybackBasis != "wechat_audio_ended" {
		t.Fatal("queued audio not distinguished")
	}
	event["basis"] = "CoreAudio_dataPlayedBack"
	if apply() {
		t.Fatal("wrong basis admitted")
	}
	event["basis"] = "wechat_audio_ended"
	event["terminal"] = "played"
	if apply() {
		t.Fatal("early final admitted")
	}
	event["completed"] = 2880
	event["terminal"] = "progress"
	if !apply() || realtimestate.ConfirmedPlayback(turn).Complete || realtimestate.PlaybackEvidence(turn).TextSource == "native_transcript_full_playback" {
		t.Fatal("progress counted as final")
	}
	event["terminal"] = "played"
	if !apply() || !turn.PlaybackFinal || !realtimestate.ConfirmedPlayback(turn).Complete || realtimestate.PlaybackEvidence(turn).Basis != "wechat_audio_ended" {
		t.Fatal("software final missing")
	}
}

// A late interrupt and a normal completion can cross on the socket.
// Only the outstanding drain can follow played, and only once.
func TestTabletLateDrainAfterPlayed(t *testing.T) {
	w := &tabletWire{}
	turn := realtimestate.NewTurn(1)
	turn.Sent, turn.Ended = 2880, true
	turn.SealForDrain()
	apply := func(terminal string, samples int) bool {
		event, err := w.normalizeReceipt(turn, map[string]any{
			"id": 1, "basis": realtimestate.WeChatPlayback, "terminal": terminal,
			"completed": samples, "accepted": samples,
		})
		return err == nil && turn.ReceiptWithBasis(event, realtimestate.WeChatPlayback)
	}
	if !apply("played", 2880) || !turn.PlaybackFinal || closed(turn.DrainDone) {
		t.Fatal("played must not release a pending drain")
	}
	if apply("played", 2880) || apply("progress", 2880) || apply("drained", 1440) || closed(turn.DrainDone) {
		t.Fatal("wrong follow-up receipt accepted")
	}
	if !apply("drained", 2880) || !closed(turn.DrainDone) {
		t.Fatal("missing acknowledgement of already played audio")
	}
	if apply("drained", 2880) {
		t.Fatal("duplicate drain receipt admitted")
	}
}

func TestTabletSend(t *testing.T) {
	sent := make(chan error, 1)
	frame := bytes.Repeat([]byte{6, 3}, 1440)
	h := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(rw, r, nil)
		if err != nil {
			sent <- err
			return
		}
		defer ws.Close()
		w := &tabletWire{ws: ws}
		for _, id := range []int64{2, 2, 7} {
			if err = w.sendAudio(id, frame); err != nil {
				sent <- err
				return
			}
		}
		sent <- w.sendAudio(7, frame[:100])
	}))
	defer h.Close()
	ws, _, e := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(h.URL, "http"), nil)
	if e != nil {
		t.Fatal(e)
	}
	defer ws.Close()
	ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	for i, id := range []uint32{2, 2, 7} {
		kind, b, err := ws.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage || len(b) != 2888 || binary.BigEndian.Uint32(b) != id || binary.BigEndian.Uint32(b[4:]) != []uint32{0, 1, 0}[i] || !bytes.Equal(frame, b[8:]) {
			t.Fatal("wrong PCM output header or data")
		}
	}
	if <-sent == nil {
		t.Fatal("short output frame")
	}
}
