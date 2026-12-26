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
				got := h.waitStatus(status)
				if first["voice_retry"] != nil || (status == homework.Failed && got["voice_retry"] != true) ||
					(status == homework.Unknown && got["voice_retry"] != nil) {
					t.Fatal("voice retry must be offered only for a confirmed failure")
				}
				// A replay can return a failed task immediately. Only the
				// authenticated panel read offers a voice retry, never this POST.
				replay := h.do(h.request("POST", "/homework", ""), 200)
				if _, offered := replay["voice_retry"]; offered || replay["ref"] != first["ref"] ||
					replay["status"] != status || attempts.Load() != 1 {
					t.Fatal("replayed upload advertised voice retry or restarted grading")
				}
				for _, intent := range []string{"progress", "explain", "repeat"} {
					prompt := h.guidance(intent, "private-再说一下结果", status)
					if status == homework.Unknown {
						if !strings.Contains(prompt, "无法确认") || !strings.Contains(prompt, "没有自动重试") || strings.Contains(prompt, "再提交") {
							t.Fatal("unknown outcome suggested another submission or claimed a result")
						}
					} else if !strings.Contains(prompt, "没成功") || !strings.Contains(prompt, "原图") ||
						!strings.Contains(prompt, "请按刚才的材料再检查一次") || strings.Contains(prompt, "再提交") {
						t.Fatal("failed analysis did not explain how to request an explicit recheck")
					}
					if h.waitStatus(status)["ref"] != first["ref"] || attempts.Load() != 1 {
						t.Fatal("question retried an unresolved check")
					}
				}
				next := h.revision("retry", "private-请按刚才的材料再检查一次", homework.Recalculate)
				call := nextHomeworkCall(t, h.calls, next["request_id"].(string))
				if attempts.Load() != 2 || next["photo_id"] != first["photo_id"] || next["ref"] == first["ref"] || call.ref.Version != 2 {
					t.Fatal("explicit retry must create one new version on the same image")
				}
				call.result <- homeworkHint
				h.play(h.speech())
				h.playback(homework.Played)
				h.losePanelPhoto(call.ref, "missing")
				if lost := h.waitStatus(homework.Failed); lost["voice_retry"] != nil || lost["photo_id"] != nil {
					t.Fatal("missing original must not offer voice retry")
				}
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

func TestHomeworkGuidanceMaterial(t *testing.T) {
	for _, terminal := range []string{"mac", "tablet"} {
		for _, tc := range []struct{ revision, text, source, status string }{
			{"", "", "题图", homework.Ready},
			{homework.OralAnswer, oralSix, "你说的答案", homework.Unknown},
			{homework.OralCondition, "private-补充分成四组，请再查", "题图和你补充的条件", homework.Retake},
			{homework.OralCondition, "private-分成四组，请重查", "你说的条件和答案", homework.Failed},
		} {
			t.Run(terminal+"/"+tc.status, func(t *testing.T) {
				h := guidanceClient(t, terminal)
				analyze := h.service().analyze
				h.service().analyze = func(ctx context.Context, s *homework.Store, scope homework.Scope, ref homework.Ref) (homework.Analysis, error) {
					a, err := analyze(ctx, s, scope, ref)
					if ref.Version == 2 && tc.status == homework.Unknown {
						return homework.Analysis{}, homework.ErrVisionUnknown
					}
					return a, err
				}
				var panel map[string]any
				if tc.revision == "" {
					panel = h.do(h.request("POST", "/homework", ""), 200)
				} else {
					h.submit(homeworkHint)
					h.play(h.speech())
					h.playback(homework.Played)
					if tc.status == homework.Failed {
						// An earlier spoken answer survives a later condition-only edit.
						oral := h.revision("answer", oralSix, homework.OralAnswer)
						nextHomeworkCall(t, h.calls, oral["request_id"].(string)).result <- homeworkHint
						h.play(h.speech())
						h.playback(homework.Played)
					}
					panel = h.revision("revision", tc.text, tc.revision)
				}
				call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
				check := func(intent, text, status string) {
					t.Helper()
					prompt := h.guidance(intent, text, status)
					if !strings.Contains(prompt, "检查的是「"+tc.source+"」") {
						t.Fatalf("%s: wrong material for %s", status, tc.source)
					}
					if status == homework.Failed && !strings.Contains(prompt, "口述补充也会保留") {
						t.Fatal("retry guidance lost the earlier oral answer")
					}
					if h.waitStatus(status)["ref"] != panel["ref"] || len(h.calls) != 0 {
						t.Fatal("status inquiry changed or resubmitted the worksheet")
					}
				}
				check("explain", "private-可以讲了吗", homework.Pending)
				check("repeat", "private-再说一次", homework.Pending)
				switch tc.status {
				case homework.Ready:
					call.result <- homeworkHint
					h.play(h.speech())
					h.playback(homework.Played)
				case homework.Retake:
					call.result <- homework.Analysis{Verdict: homework.VerdictInsufficient, Reason: "private-模糊", Clarification: "请拍清题目。"}
					h.play(h.expectSpeech("请拍清题目。"))
					h.playback(homework.Played)
				default:
					call.result <- homework.Analysis{}
					h.waitStatus(tc.status)
				}
				check("progress", "private-查好了吗", tc.status)
				if tc.status == homework.Failed {
					if h.waitStatus(tc.status)["voice_retry"] != true {
						t.Fatal("failed spoken revision did not offer a voice retry")
					}
					next := h.revision("retry", "private-请按刚才的材料再检查一次", homework.Recalculate)
					retry := nextHomeworkCall(t, h.calls, next["request_id"].(string))
					current, err := h.service().store.Current(h.scope)
					if err != nil || current.Ref != retry.ref || current.Version != call.ref.Version+1 ||
						current.PhotoID != panel["photo_id"] || current.OralAnswer != oralSix ||
						current.OralCondition != tc.text || next["voice_retry"] != nil {
						t.Fatal("explicit retry lost the retained photo, answer or condition")
					}
					retry.result <- homeworkHint
					h.play(h.speech())
					h.playback(homework.Played)
					if h.waitStatus(homework.Ready)["voice_retry"] != nil || len(h.calls) != 0 {
						t.Fatal("successful recheck offered or issued another retry")
					}
				}
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}

// A new capture ID does not make an unchanged answer a retry request.
func TestHomeworkRepeatedAnswerAfterUnknown(t *testing.T) {
	checkRepeatedAnswer(t, homework.Unknown, homework.ErrVisionUnknown, "没有自动重试")
}

func TestHomeworkRepeatedAnswerAfterFailure(t *testing.T) {
	checkRepeatedAnswer(t, homework.Failed, homework.ErrVisionFailed, "请按刚才的材料再检查一次")
}

func checkRepeatedAnswer(t *testing.T, status string, failure error, guidance string) {
	t.Helper()
	for _, terminal := range []string{"mac", "tablet"} {
		const both = "private-题目是四组，我改成每组六支了"
		for _, tc := range []struct{ kind, text, source, nextKind, nextText string }{
			{homework.OralAnswer, oralSix, "你说的答案", homework.Recalculate, "private-请按刚才的材料再检查一次"},
			{homework.OralAnswer, both, "你说的答案", homework.OralBoth, both},
			{homework.OralBoth, both, "你说的条件和答案", homework.OralAnswer, "private-我又改成每组八支了"},
		} {
			runRepeatedAnswer(t, terminal+"/"+tc.kind+"/"+tc.nextKind, tc.text, func(t *testing.T, original, repeat, recorded string) {
				h := guidanceClient(t, terminal)
				var attempts atomic.Int32
				analyze := h.service().analyze
				h.service().analyze = func(ctx context.Context, s *homework.Store, scope homework.Scope, ref homework.Ref) (homework.Analysis, error) {
					attempts.Add(1)
					a, err := analyze(ctx, s, scope, ref)
					if ref.Version == 2 {
						return homework.Analysis{}, failure
					}
					return a, err
				}
				first := h.submit(homeworkHint)
				h.play(h.speech())
				h.playback(homework.Played)
				panel := h.revision("edit", original, tc.kind)
				call := nextHomeworkCall(t, h.calls, panel["request_id"].(string))
				call.result <- homework.Analysis{}
				h.waitStatus(status)

				h.ask("same-again", repeat)
				h.classify(repeat, tc.kind)
				h.waitInputRetired()
				current, err := h.service().store.Current(h.scope)
				if err != nil || current.Ref != call.ref || current.PhotoID != first.Token || current.Status != status || attempts.Load() != 2 ||
					current.OralAnswer != original || (tc.kind == homework.OralBoth && current.OralCondition != original) {
					t.Fatalf("could not verify the original %s check after a repeat: %v", status, err)
				}
				if len(current.FollowUps) != 1 {
					t.Fatalf("expected one follow-up after %s, got %d entries", status, len(current.FollowUps))
				}
				if current.FollowUps[0] != recorded {
					t.Fatalf("saved follow-up content mismatch after %s", status)
				}
				req, data := h.nextRequest()
				prompt := req.settings["instructions"].(string)
				if len(data) != 2 || data["intent"] != "progress" || data["status"] != status ||
					!strings.Contains(prompt, guidance) || !strings.Contains(prompt, "检查的是「"+tc.source+"」") ||
					strings.Contains(prompt, "private-") || req.settings["tools"] != nil {
					t.Fatal("repeat must only report the unresolved status and material source")
				}
				h.play(req.upstream)
				after := h.waitStatus(status)
				if after["ref"] != panel["ref"] || len(h.calls) != 0 || (after["voice_retry"] == true) != (status == homework.Failed) {
					t.Fatal("status reply changed the worksheet")
				}

				next := h.revision("next", tc.nextText, tc.nextKind)
				recheck := nextHomeworkCall(t, h.calls, next["request_id"].(string))
				answer, condition := original, current.OralCondition
				if tc.nextKind != homework.Recalculate {
					answer = tc.nextText
				}
				if tc.nextKind == homework.OralBoth {
					condition = tc.nextText
				}
				updated, err := h.service().store.Current(h.scope)
				if err != nil || updated.Ref != recheck.ref || updated.Version != 3 || updated.PhotoID != first.Token ||
					updated.OralAnswer != answer || updated.OralCondition != condition || attempts.Load() != 3 {
					t.Fatal("explicit retry or changed answer did not check the right material exactly once")
				}
				recheck.result <- homeworkHint
				h.play(h.speech())
				h.playback(homework.Played)
				h.disconnect()
				h.noPrivateRecords()
			})
		}
	}
}
