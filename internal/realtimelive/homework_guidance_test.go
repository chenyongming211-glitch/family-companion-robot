package realtimelive

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"familyrobot/internal/homework"
)

func guidanceClient(t *testing.T, terminal string) *homeworkSpeechClient {
	if terminal == "mac" {
		return newHomeworkSpeechClient(t, "C", true)
	}
	_, c, a := tabletClients(t)
	h := setupHomeworkSpeech(t, c, "C")
	c.connectTablet(true)
	h.session = c.app.activeHomeworkSession(c.id, c.sessionID)
	h.scope, _ = a.resolve()
	c.waitStatus("empty")
	return h
}

func (h *homeworkSpeechClient) guidance(intent, text, status string) string {
	h.t.Helper()
	h.ask(intent, text)
	h.classify(text, intent)
	req, data := h.nextRequest()
	want := 1
	if status != "" {
		want++
		if data["status"] != status {
			h.t.Fatal("spoken status disagrees with stored result")
		}
	}
	prompt := req.settings["instructions"].(string)
	if len(data) != want || data["intent"] != intent || req.settings["tools"] != nil || strings.Contains(prompt, "private-") {
		h.t.Fatal("guidance received extra material or enabled tools")
	}
	if intent == "cancel" || intent == "switch" {
		if codes := strings.Join(h.statusFrames(), ","); !strings.Contains(codes, "homework_changed") {
			h.t.Fatal("cancellation did not notify the panel")
		}
	}
	h.play(req.upstream)
	return prompt
}

func TestHomeworkGuidancePhoto(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		for _, intent := range []string{"select_photo", "clarify", "resubmit", "switch", "cancel"} {
			t.Run(terminal+"/"+intent, func(t *testing.T) {
				h := guidanceClient(t, terminal)
				active := intent != "select_photo" && intent != "clarify"
				if active {
					h.submit(homeworkHint)
					h.play(h.speech())
					h.playback(homework.Played)
				}
				prompt := h.guidance(intent, "private-作业请求", "")
				status := "empty"
				if active {
					status = homework.Ready
				}
				if intent == "cancel" || intent == "switch" {
					status = homework.Canceled
					if !strings.Contains(prompt, "已取消") {
						t.Fatal("missing cancellation acknowledgement")
					}
				}
				if intent == "resubmit" && (!strings.Contains(prompt, "说出") || !strings.Contains(prompt, "新答案")) {
					t.Fatal("missing spoken correction option")
				}
				switch {
				case intent == "cancel":
					if strings.Contains(prompt, "选图") || strings.Contains(prompt, "拍") || strings.Contains(prompt, "新题") {
						t.Fatal("cancel should not request another picture")
					}
				case terminal == "tablet":
					if strings.Contains(prompt, "选") || !strings.Contains(prompt, "拍") {
						t.Fatal("tablet was told to select an image")
					}
					if intent != "clarify" && (!strings.Contains(prompt, "重新开始对话") || !strings.Contains(prompt, "确认检查")) {
						t.Fatal("tablet missing reconnect or confirmation after taking a photo")
					}
				default:
					if !strings.Contains(prompt, "选") || strings.Contains(prompt, "重新开始对话") {
						t.Fatal("Mac should choose a local file without hanging up")
					}
				}
				if terminal == "tablet" && intent == "cancel" {
					// A canceled upload can still be visible without a submit button.
					guide := h.guidance("select_photo", "private-再检查一下", "")
					if !strings.Contains(guide, "未提交的新照片") || !strings.Contains(guide, "允许检查") ||
						!strings.Contains(guide, "拍清") || strings.Contains(guide, "有预览就") {
						t.Fatal("canceled preview mistaken for a submittable draft")
					}
				}
				h.waitStatus(status)
				if len(h.calls) != 0 {
					t.Fatal("guidance triggered another check")
				}
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

func TestHomeworkGuidanceRecovery(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		for _, status := range []string{homework.Unknown, homework.Failed} {
			t.Run(terminal+"/"+status, func(t *testing.T) {
				h := guidanceClient(t, terminal)
				var attempts atomic.Int32
				analyze := h.service().analyze
				h.service().analyze = func(ctx context.Context, s *homework.Store, scope homework.Scope, ref homework.Ref) (homework.Analysis, error) {
					if attempts.Add(1) == 1 {
						if status == homework.Unknown {
							return homework.Analysis{}, homework.ErrVisionUnknown
						}
						return homework.Analysis{}, homework.ErrVisionFailed
					}
					return analyze(ctx, s, scope, ref)
				}
				first := h.do(h.request("POST", "/homework", ""), 200)
				h.waitStatus(status)
				for _, intent := range []string{"progress", "explain", "repeat"} {
					prompt := h.guidance(intent, "private-再说一下结果", status)
					if status == homework.Unknown {
						if !strings.Contains(prompt, "无法确认") || !strings.Contains(prompt, "没有自动重试") || strings.Contains(prompt, "再提交") {
							t.Fatal("unknown outcome suggested another submission or claimed a result")
						}
					} else if !strings.Contains(prompt, "没成功") || !strings.Contains(prompt, "原图") || strings.Contains(prompt, "再提交") {
						t.Fatal("failed analysis did not explain how to request an explicit recheck")
					}
					if h.waitStatus(status)["ref"] != first["ref"] || attempts.Load() != 1 {
						t.Fatal("question retried an unresolved check")
					}
				}
				next := h.revision("retry", "private-请用原图再检查一次", homework.Recalculate)
				call := nextHomeworkCall(t, h.calls, next["request_id"].(string))
				if attempts.Load() != 2 || next["photo_id"] != first["photo_id"] || next["ref"] == first["ref"] || call.ref.Version != 2 {
					t.Fatal("explicit retry must create one new version on the same image")
				}
				call.result <- homeworkHint
				h.play(h.speech())
				h.playback(homework.Played)
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}
