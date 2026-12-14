package realtimelive

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"familyrobot/internal/homework"
)

func (h *homeworkSpeechClient) corruptHomework() {
	h.t.Helper()
	paths, err := filepath.Glob(filepath.Join(h.app.root, ".homework", "*.jpg"))
	if err != nil || len(paths) != 1 {
		h.t.Fatal("expected one synthetic JPEG")
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		h.t.Fatal(err)
	}
	data[len(data)/2] ^= 1
	if err := os.WriteFile(paths[0], data, 0600); err != nil {
		h.t.Fatal(err)
	}
}

func TestHomeworkCorruptRetry(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	ref := h.submit(homeworkHint)
	h.play(h.speech())
	h.playback(homework.Played)
	h.corruptHomework()
	lost := h.waitStatus(homework.Failed)
	if lost["ref"] != homeworkRef(ref) || lost["hint"] != nil {
		t.Fatal("lost recovery reference or stale hint")
	}
	h.do(h.request("POST", "/homework", ""), 503)
	if len(h.calls) != 0 || len(h.requests) != 0 {
		t.Fatal("corrupt retry restarted analysis or speech")
	}
	req := h.request("POST", "/homework", homeworkRef(ref))
	req.Header.Set("X-Homework-Request", hwSecond)
	h.do(req, 200)
	call := nextHomeworkCall(t, h.calls, hwSecond)
	call.result <- homeworkHint
	h.play(h.speech())
	h.playback(homework.Played)
}

func TestHomeworkEmptyPrivacy(t *testing.T) {
	for _, state := range []string{"initial", "cancel", "clear", "corrupt"} {
		t.Run(state, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", true)
			ordinary := h.observeOrdinary()
			expected := "empty"
			if state != "initial" {
				ref := h.submit(homeworkHint)
				h.play(h.speech())
				h.playback(homework.Played)
				switch state {
				case "cancel":
					h.do(h.request("POST", "/homework/cancel", homeworkRef(ref)), 200)
					expected = homework.Canceled
				case "clear":
					h.do(h.request("DELETE", "/homework", homeworkRef(ref)), 200)
				case "corrupt":
					h.corruptHomework()
					expected = homework.Failed
					h.waitStatus(expected)
				}
			}
			h.ask("correction", oralSix)
			h.session.mu.Lock()
			leaked := h.session.lastInput == nil || (h.session.output != nil && h.session.output.turn.User != "")
			h.session.mu.Unlock()
			if leaked {
				t.Fatal("empty-panel answer entered ordinary history before classification")
			}
			req, input := h.nextRequest()
			instructions := req.settings["instructions"].(string)
			tools, _ := req.settings["tools"].([]any)
			if len(tools) != 1 || !strings.Contains(instructions, "没有有效题图") || strings.Contains(instructions, "有一张当前题图") || input["current_request"] != oralSix || len(input) != 2 {
				t.Fatal("classifier assumed a photo or received extra material")
			}
			spec := object(object(tools[0])["function"])
			intents := object(object(object(spec["parameters"])["properties"])["intent"])["enum"].([]any)
			if len(intents) != 3 || !slices.Contains(intents, "ordinary") || !slices.Contains(intents, "select_photo") || !slices.Contains(intents, "clarify") {
				t.Fatal("empty classifier exposed a mutation capability")
			}
			h.decide(req.upstream, `{"intent":"select_photo"}`, "completed")
			speech, data := h.nextRequest()
			if len(data) != 1 || data["intent"] != "select_photo" || speech.settings["tools"] != nil {
				t.Fatal("missing private photo guidance")
			}
			guidance := speech.settings["instructions"].(string)
			if !strings.Contains(guidance, "还缺题图，请在作业面板选好完整照片，再确认检查") ||
				!strings.Contains(guidance, "不要说具体按钮名称") || !strings.Contains(guidance, "取消或暂停") ||
				strings.Contains(guidance, "选题图") || strings.Contains(guidance, "改后再查") || strings.Contains(guidance, "换题") {
				t.Fatal("photo guidance must work across panel states without naming buttons or implying a pause")
			}
			h.play(speech.upstream)
			if got := h.waitStatus(expected); got["answer_source"] != nil || got["oral_condition"] != nil || len(h.calls) != 0 || len(ordinary) != 0 {
				t.Fatal("empty-panel check mutated the task or reached ordinary generation")
			}
			h.ask("chat", "讲个故事")
			h.classify("讲个故事", "ordinary")
			h.expectOrdinary(ordinary, "讲个故事")
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkEmptyInvalidIntent(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	for _, intent := range []string{"oral_answer", "cancel", "recalculate"} {
		h.ask(intent, oralSix)
		h.classify(oralSix, intent)
		req, data := h.nextRequest()
		if data["intent"] != "clarify" || len(data) != 1 || !strings.Contains(req.settings["instructions"].(string), "没有有效题图") {
			t.Fatal("invalid empty-panel action did not fail closed")
		}
		h.play(req.upstream)
	}
	if len(h.calls) != 0 || len(h.waitStatus("empty")) != 1 {
		t.Fatal("attempted a visual job without a photo")
	}
	h.disconnect()
	h.noPrivateRecords()
}

func TestHomeworkEmptyLateInput(t *testing.T) {
	for _, action := range []string{"upload", "revoke", "late-final", "enable"} {
		t.Run(action, func(t *testing.T) {
			h := newHomeworkSpeechClient(t, "C", action != "enable")
			ordinary := h.observeOrdinary()
			h.capture("before")
			switch action {
			case "revoke":
				h.final("before", oralSix)
				ws := h.selector(oralSix)
				h.app.mu.Lock()
				h.app.leases[h.id].revoked = true
				h.app.mu.Unlock()
				h.decide(ws, `{"intent":"ordinary"}`, "completed")
			case "enable":
				h.waitStatus("empty")
				h.final("before", oralSix)
			default:
				opened := h.session.homeworkTopic.Load()
				if action == "upload" {
					h.final("before", oralSix)
					_ = h.selector(oralSix)
				}
				h.do(h.request("POST", "/homework", ""), 200)
				if opened == nil || opened.ctx.Err() == nil || opened == h.session.homeworkTopic.Load() {
					t.Fatal("photo upload retained an empty-panel capture")
				}
				call := nextHomeworkCall(t, h.calls, hwFirst)
				if action == "late-final" {
					h.final("before", oralSix)
				}
				h.waitInputRetired()
				if got := h.waitStatus(homework.Pending); got["ref"] != homeworkRef(call.ref) || call.ctx.Err() != nil {
					t.Fatal("old capture took over a later photo")
				}
			}
			h.waitInputRetired()
			h.session.mu.Lock()
			count := len(h.session.history)
			h.session.mu.Unlock()
			if count > 0 || len(h.calls) > 0 || len(h.requests) > 0 || len(ordinary) > 0 {
				t.Fatal("stale input crossed its panel or authorization boundary")
			}
			h.disconnect()
			h.noPrivateRecords()
		})
	}
}

func TestHomeworkNegativeRevisionGuidance(t *testing.T) {
	h := newHomeworkSpeechClient(t, "C", true)
	ref := h.submit(homeworkHint)
	h.play(h.speech())
	h.playback(homework.Played)
	h.ask("hesitation", "private-我改成每组六支了，先别检查，我再想想")
	req, _ := h.nextRequest()
	prompt := req.settings["instructions"].(string)
	if !strings.Contains(prompt, "否定") || !strings.Contains(prompt, "犹豫") || !strings.Contains(prompt, "禁止重新检查") {
		t.Fatal("negated change not excluded from revision intents")
	}
	h.decide(req.upstream, `{"intent":"stop"}`, "completed")
	h.waitInputRetired()
	if h.waitStatus(homework.Ready)["ref"] != homeworkRef(ref) || len(h.calls) != 0 {
		t.Fatal("stop triggered a new check")
	}
}
