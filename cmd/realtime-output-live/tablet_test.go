package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"familyrobot/internal/management"
	"familyrobot/internal/realtimelive"
	"familyrobot/internal/realtimestate"
	"github.com/gorilla/websocket"
)

// The only fake is the model upstream. Emit a deterministic transcript after
// forty 20ms chunks and enough audio to require playback credit.
func tabletProvider(w http.ResponseWriter, r *http.Request) {
	c, e := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if e != nil {
		return
	}
	defer c.Close()
	type event = map[string]any
	c.WriteJSON(event{"type": "session.created"})
	var updates, frames int
	for {
		var msg event
		if c.ReadJSON(&msg) != nil {
			return
		}
		switch msg["type"] {
		case "session.update":
			updates++
			c.WriteJSON(event{"type": "session.updated", "session": event{"enable_search": false}})
		case "input_audio_buffer.append":
			if updates != 2 {
				continue
			}
			if msg["audio"] != base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{10, 12}, 320)) {
				return
			}
			frames++
			if frames == 40 {
				c.WriteJSON(event{"type": "input_audio_buffer.speech_started", "item_id": "child", "audio_start_ms": 0})
				c.WriteJSON(event{"type": "input_audio_buffer.speech_stopped", "item_id": "child", "audio_end_ms": 780})
				c.WriteJSON(event{"type": "conversation.item.input_audio_transcription.completed", "item_id": "child", "transcript": "说一句你好"})
			}
		case "input_audio_buffer.commit":
			c.WriteJSON(event{"type": "input_audio_buffer.committed"})
		case "response.create":
			c.WriteJSON(event{"type": "response.created", "response": event{"id": "r"}})
			c.WriteJSON(event{"type": "response.audio.delta", "response_id": "r", "delta": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{22, 7}, 1440*8))})
			c.WriteJSON(event{"type": "response.audio_transcript.done", "response_id": "r", "transcript": "你好呀"})
			c.WriteJSON(event{"type": "response.done", "response": event{"id": "r", "status": "completed"}})
		}
	}
}
func TestTabletFamilyVoice(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("private control socket requires root")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "config.json")
	password, err := management.HashPassword("synthetic-test-voice")
	if err != nil {
		t.Fatal(err)
	}
	cfg := management.Config{SchemaVersion: 1, Families: []management.FamilyConfig{{ID: "home", Name: "家庭"}}, Accounts: []management.AccountConfig{{ID: "parent", Username: "parent", Password: password, Memberships: []management.Membership{{FamilyID: "home", CanAddDevices: true}}}}}
	if err := management.WritePrivateConfig(file, cfg); err != nil {
		t.Fatal(err)
	}
	provider := httptest.NewServer(http.HandlerFunc(tabletProvider))
	defer provider.Close()
	product, err := realtimestate.LoadProduct("../../config/product-identity.json")
	if err != nil {
		t.Fatal(err)
	}
	off := false
	records := t.TempDir()
	voice := realtimelive.NewServer(realtimelive.Config{Synthetic: true, URL: "ws" + strings.TrimPrefix(provider.URL, "http"), Key: "test", Search: &off, VoiceRouteForDevice: management.NewVoiceRouteResolver(file)}, product, records, "test")
	defer voice.CloseActive(t.Context())
	path := filepath.Join(dir, "voice.sock")
	ln, err := realtimelive.ListenMemoryControl(path)
	if err != nil {
		t.Fatal(err)
	}
	bridge := &http.Server{Handler: privateControlHandler(voice, file), ReadTimeout: 5 * time.Second}
	go bridge.Serve(ln)
	defer bridge.Close()
	mgr, err := management.NewServer(cfg, management.Options{ConfigPath: file, MemoryControlSocket: path, RecordsPath: records, AuditPath: filepath.Join(dir, "audit")})
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(mgr)
	defer api.Close()
	var cookie *http.Cookie
	post := func(path, body, bearer string) map[string]string {
		t.Helper()
		req, _ := http.NewRequest("POST", api.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		} else if cookie != nil {
			req.AddCookie(cookie)
		}
		res, e := api.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s status %d", path, res.StatusCode)
		}
		if path == "/api/family/login" {
			cookie = res.Cookies()[0]
			return nil
		}
		var obj map[string]string
		if json.NewDecoder(res.Body).Decode(&obj) != nil {
			t.Fatal("bad response")
		}
		return obj
	}
	post("/api/family/login", `{"username":"parent","password":"synthetic-test-voice"}`, "")
	auth := post("/api/family/tablets", `{"family_id":"home"}`, "")
	ticket := post("/api/tablet/ticket", "{}", auth["credential"])
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(api.URL, "http")+"/api/tablet/live", http.Header{"Authorization": {"Bearer " + ticket["ticket"]}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	var ready map[string]any
	if ws.ReadJSON(&ready) != nil || ready["type"] != "ready" || ready["session_id"] == nil {
		t.Fatal("missing private ready")
	}
	frame := append(make([]byte, 4), bytes.Repeat([]byte{10, 12}, 320)...)
	for i := range 40 {
		binary.BigEndian.PutUint32(frame, uint32(i))
		if err := ws.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			t.Fatal(err)
		}
	}
	var packets int
	var id uint32
	receipt := func(terminal string) {
		if ws.WriteJSON(map[string]any{"type": "receipt", "session_id": ready["session_id"], "id": id, "terminal": terminal, "accepted": packets * 1440, "completed": packets * 1440, "basis": "wechat_audio_ended"}) != nil {
			t.Fatal("receipt failed")
		}
	}
	for {
		k, b, e := ws.ReadMessage()
		if e != nil {
			t.Fatalf("voice stopped after %d packets: %v", packets, e)
		}
		if k == websocket.BinaryMessage {
			if len(b) != 2888 || id == 0 || binary.BigEndian.Uint32(b) != id || binary.BigEndian.Uint32(b[4:]) != uint32(packets) || !bytes.Equal(b[8:], bytes.Repeat([]byte{22, 7}, 1440)) {
				t.Fatal("unexpected downlink PCM")
			}
			packets++
			receipt("progress")
			continue
		}
		var m map[string]any
		if json.Unmarshal(b, &m) != nil || m["session_id"] != ready["session_id"] || m["generated_text"] != nil {
			t.Fatal("identity or transcript leak")
		}
		if m["type"] == "begin" {
			id = uint32(m["id"].(float64))
		}
		if m["type"] == "end" {
			if packets != 8 {
				t.Fatalf("packets: %d", packets)
			}
			receipt("played")
			break
		}
		if m["code"] == "turn_failed" {
			t.Fatal("voice generation failed")
		}
	}
	if ws.WriteJSON(map[string]any{"type": "stop", "session_id": ready["session_id"]}) != nil {
		t.Fatal("stop failed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	if _, _, e := ws.ReadMessage(); e == nil {
		t.Fatal("stop ignored")
	}
	if err := voice.CloseActive(ctx); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(records, "*", "session.json"))
	if len(files) != 1 {
		t.Fatal("missing session")
	}
	info, err := realtimelive.ReadSessionInfo(filepath.Dir(files[0]))
	if err != nil || info.EndReason != "client_stop" || info.DeviceID != auth["device_id"] || info.ClientType != "wechat_tablet" {
		t.Fatalf("wrong owner or stop reason %s", info.EndReason)
	}
	raw, _ := os.ReadFile(filepath.Join(filepath.Dir(files[0]), "events.jsonl"))
	if !bytes.Contains(raw, []byte(`"basis":"wechat_audio_ended"`)) || bytes.Contains(raw, []byte(auth["credential"])) || bytes.Contains(raw, []byte(ticket["ticket"])) {
		t.Fatal("missing software evidence or leaked credential")
	}
}
