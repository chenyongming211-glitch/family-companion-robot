package realtimelive

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"familyrobot/internal/homework"
	"familyrobot/internal/reminder"
	"familyrobot/internal/voiceidentity"
)

func TestMacFeatureRollback(t *testing.T) {
	root := t.TempDir()
	registry, err := voiceidentity.Open(filepath.Join(root, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	mac, key, err := registry.Enroll("mac_native")
	if err != nil {
		t.Fatal(err)
	}
	var revised homework.Task
	round := func(enabled bool, check func(*Server, *Session)) {
		t.Helper()
		config := Config{URL: "wss://dashscope.aliyuncs.com", Key: "synthetic", MemoryEnabled: true}
		if enabled {
			config.HomeworkDevice, config.ReminderDevice = mac.ID, mac.ID
		}
		app := NewServer(config, nil, root, "rollback")
		defer func() {
			if err := app.CloseActive(t.Context()); err != nil {
				t.Fatal(err)
			}
		}()
		if err := app.InitializationError(); err != nil {
			t.Fatal(err)
		}
		pair := httptest.NewRequest("POST", "/pair", strings.NewReader(`{"device_id":"`+mac.ID+`","client_version":"rollback"}`))
		pair.Header.Set("Authorization", "Bearer "+key)
		owner, status := app.pairOwner(pair)
		if status != 200 || owner.DeviceID != mac.ID || owner.ClientType != "mac_native" {
			t.Fatal("Mac identity unavailable")
		}
		dir, err := app.sessionDirectory(owner)
		if err != nil {
			t.Fatal(err)
		}
		s := app.newSession(nil, dir)
		defer s.cancel()
		if err := s.loadMemory(); err != nil {
			t.Fatal(err)
		}
		handler := app.Handler()
		get := func(path string, want int) []byte {
			t.Helper()
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("Authorization", "Bearer "+key)
			r.Header.Set("X-Device-ID", mac.ID)
			r.Header.Set("X-Session-ID", s.rec.owner.SessionID)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s returned %d, want %d", path, w.Code, want)
			}
			return w.Body.Bytes()
		}
		var health map[string]any
		if json.Unmarshal(get("/healthz", 200), &health) != nil || health["ready"] != true || health["memory_ready"] != true {
			t.Fatal("voice or memory unavailable")
		}
		if !enabled {
			get("/homework", 404)
			get("/reminders", 404)
			check(app, s)
			return
		}
		app.mu.Lock()
		lease := app.reserveLocked(mac.ID)
		app.mu.Unlock()
		if lease == nil {
			t.Fatal("Mac lease unavailable")
		}
		defer app.releaseLease(lease)
		if s.enableHomework == nil || !s.enableHomework(s) {
			t.Fatal("Mac homework unavailable")
		}
		get("/reminders", 200)
		check(app, s)
		var panel map[string]any
		if json.Unmarshal(get("/homework", 200), &panel) != nil || panel["ref"] != homeworkRef(revised.Ref) || panel["answer_source"] != "oral" {
			t.Fatal("Mac panel missing oral revision")
		}
	}

	scope := homework.Scope{Owner: "mac_native:" + mac.Digest, Device: mac.ID}
	answer := homeworkHint
	answer.Answer, answer.Verdict, answer.Hint = "6", "correct", "private-平均分对了"
	var original []byte
	var scheduled reminder.Item
	const before, during = "蓝风筝飞上天了", "小船靠岸了"
	round(true, func(app *Server, s *Session) {
		store := app.homework.store
		first, photo, err := store.Accept(scope, homework.Submission{TaskID: hwTask, RequestID: hwFirst, Photo: homeworkTestPhoto(t)})
		if err != nil {
			t.Fatal(err)
		}
		original = photo
		revised, _, err = store.Accept(scope, homework.Submission{Base: first.Ref, TaskID: hwTask, RequestID: hwSecond, Revision: homework.OralAnswer, Question: oralSix})
		if err != nil || revised.PhotoID != first.Token {
			t.Fatalf("oral revision failed to reuse original photo: %v", err)
		}
		if err := store.Complete(scope, revised.Ref, answer, nil); err != nil {
			t.Fatal(err)
		}
		reminders, who := app.remindersFor(s.rec.owner)
		scheduled, err = reminders.Schedule(who, reminder.Request{Key: "one", Recipient: "我", Text: "带水杯", Zone: "Asia/Shanghai", Due: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		rememberedTurn(s, "讲风筝", before, true)
		rememberedTurn(s, oralSix, answer.Hint, true).homeworkAllowed = s.homeworkActive
		if err := s.checkpointMemory(); err != nil {
			t.Fatal(err)
		}
	})

	round(false, func(app *Server, s *Session) {
		if got := memoryContext(t, s); !strings.Contains(got, before) || strings.Contains(got, "private-") {
			t.Fatal("ordinary memory lost or homework leaked during rollback")
		}
		rememberedTurn(s, "讲小船", during, true)
		if err := s.checkpointMemory(); err != nil {
			t.Fatal(err)
		}
	})

	// Reopen the same data after rollback.
	round(true, func(app *Server, s *Session) {
		store := app.homework.store
		task, err := store.Current(scope)
		if err != nil || task.Ref != revised.Ref || task.Version != 2 || task.PhotoID != revised.PhotoID ||
			task.OralAnswer != oralSix || task.Status != homework.Ready || task.Analysis != answer {
			t.Fatalf("oral revision changed after restore: %v", err)
		}
		photo, err := store.Photo(scope, task.Ref)
		if err != nil || !bytes.Equal(photo, original) {
			t.Fatalf("original photo changed after restore: %v", err)
		}
		reminders, who := app.remindersFor(s.rec.owner)
		items, err := reminders.List(who)
		if err != nil || len(items) != 1 || items[0].ID != scheduled.ID || items[0].Request != scheduled.Request || items[0].Status != reminder.Scheduled {
			t.Fatalf("scheduled reminder changed or duplicated: %v", err)
		}
		got := memoryContext(t, s)
		if !strings.Contains(got, before) || !strings.Contains(got, during) || strings.Contains(got, "private-") {
			t.Fatal("ordinary memory lost or homework leaked after restore")
		}
	})
}
