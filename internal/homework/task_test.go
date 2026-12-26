package homework

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"slices"
	"strings"
	"sync"
	"testing"
)

var family = Scope{Owner: "family/member@binding-1", Device: "tablet"}

func openTasks(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	})
	return s
}

func submission(t *testing.T) Submission {
	t.Helper()
	return Submission{TaskID: "题1", RequestID: "甲", Question: "检查第一题", Photo: visionPhoto(t)}
}

func acceptTask(t *testing.T, s *Store, owner Scope, req Submission) Task {
	t.Helper()
	task, photo, err := s.Accept(owner, req)
	if err != nil || len(photo) == 0 || task.Status != Pending || task.Version != req.Base.Version+1 {
		t.Fatalf("accept status=%q version=%d photo=%d error=%v", task.Status, task.Version, len(photo), err)
	}
	return task
}

func result(answer string) Analysis {
	return Analysis{Problem: "24 ÷ 4", Answer: answer, Verdict: VerdictCorrect, KeyFacts: "24 ÷ 4 = 6", Reason: "平均分", Hint: "算式正确"}
}

func TestTaskOutOfOrder(t *testing.T) {
	s := openTasks(t, t.TempDir())
	req := submission(t)
	first := acceptTask(t, s, family, req)
	// Simulate a provider that ignores cancellation. Only the test controls
	// when each result becomes available, including the old result after v2.
	analyze := func(task Task) (chan Analysis, chan error) {
		resume, done := make(chan Analysis), make(chan error, 1)
		go func() { done <- s.Complete(family, task.Ref, <-resume, nil) }()
		return resume, done
	}
	old, oldDone := analyze(first)
	req.Base, req.RequestID = first.Ref, "乙"
	var retake bytes.Buffer
	if err := png.Encode(&retake, image.NewGray(image.Rect(0, 0, 24, 16))); err != nil {
		t.Fatal(err)
	}
	req.Photo = retake.Bytes()
	second := acceptTask(t, s, family, req)
	newer, newDone := analyze(second)
	newer <- result("6")
	if err := <-newDone; err != nil {
		t.Fatal(err)
	}
	old <- result("旧答案")
	if err := <-oldDone; !errors.Is(err, ErrStale) {
		t.Fatalf("old result accepted: %v", err)
	}
	got, err := s.Current(family)
	if err != nil || got.Ref != second.Ref || got.Version != 2 || got.Analysis.Answer != "6" || got.Status != Ready {
		t.Fatalf("lost current answer: %+v %v", got, err)
	}
	var spoken []string
	for _, ref := range []Ref{first.Ref, second.Ref, second.Ref} {
		if task, err := s.Claim(family, ref); err == nil {
			spoken = append(spoken, task.RequestID)
		}
	}
	if !slices.Equal(spoken, []string{"乙"}) {
		t.Fatalf("claimed %v", spoken)
	}
	if err := s.Complete(family, second.Ref, result("重复"), nil); !errors.Is(err, ErrStale) {
		t.Fatalf("duplicate callback: %v", err)
	}
}

func TestTaskVersionAndRequest(t *testing.T) {
	s := openTasks(t, t.TempDir())
	req := submission(t)
	first := acceptTask(t, s, family, req)
	for _, change := range []func(*Ref){
		func(r *Ref) { r.Version++ }, func(r *Ref) { r.RequestID = "乙" },
		func(r *Ref) { r.TaskID = "题2" }, func(r *Ref) { r.Token = "other" },
	} {
		other := first.Ref
		change(&other)
		if err := s.Complete(family, other, result("过时"), nil); !errors.Is(err, ErrStale) {
			t.Fatalf("accepted mismatched result %+v: %v", other, err)
		}
	}
	if err := s.Complete(family, first.Ref, result("6"), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.FollowUp(family, first.Ref, "为什么"); err != nil {
		t.Fatal(err)
	}
	req.Base, req.RequestID, req.Question = first.Ref, "乙", "我把答案改成 6，请重算"
	second := acceptTask(t, s, family, req)
	if second.Question != req.Question || second.Analysis != (Analysis{}) || len(second.FollowUps) != 0 {
		t.Fatal("revision inherited stale material")
	}
	req.RequestID = "丙"
	if _, job, err := s.Accept(family, req); !errors.Is(err, ErrStale) || job != nil {
		t.Fatalf("stale upload started analysis: %v", err)
	}
	req.Base, req.TaskID = second.Ref, "题2"
	third := acceptTask(t, s, family, req)
	req.Base, req.TaskID, req.RequestID = third.Ref, first.TaskID, "丁"
	fourth := acceptTask(t, s, family, req)
	if err := s.Complete(family, second.Ref, result("旧题"), nil); !errors.Is(err, ErrStale) {
		t.Fatal("accepted replaced task")
	}
	if _, err := s.Claim(family, first.Ref); err == nil {
		t.Fatal("claimed old explanation")
	}
	req.Base, req.RequestID = fourth.Ref, first.RequestID
	if _, job, err := s.Accept(family, req); err == nil || job != nil {
		t.Fatal("reused previous request ID with new parameters")
	}
}

func TestTaskConcurrentDuplicate(t *testing.T) {
	s := openTasks(t, t.TempDir())
	req := submission(t)
	var group sync.WaitGroup
	jobs := make(chan Ref, 12)
	for range cap(jobs) {
		group.Go(func() {
			task, photo, err := s.Accept(family, req)
			if err != nil || task.Version != 1 {
				t.Errorf("duplicate rejected: %v", err)
			}
			if len(photo) > 0 {
				jobs <- task.Ref
			}
		})
	}
	group.Wait()
	if len(jobs) != 1 {
		t.Fatalf("analysis launches = %d", len(jobs))
	}
	ref := <-jobs
	for _, change := range []func(*Submission){
		func(r *Submission) { r.Base = ref }, func(r *Submission) { r.TaskID += "二" },
		func(r *Submission) { r.Photo = append(bytes.Clone(r.Photo), 1) },
		func(r *Submission) { r.Photo = []byte("invalid replacement") },
		func(r *Submission) { r.Question += "重算" },
	} {
		changed := req
		change(&changed)
		if _, job, err := s.Accept(family, changed); !errors.Is(err, ErrConflict) || job != nil {
			t.Fatalf("same request ID with different parameters: %v", err)
		}
	}
}

func TestTaskInput(t *testing.T) {
	s := openTasks(t, t.TempDir())
	for _, change := range []func(*Submission){
		func(r *Submission) { r.Photo = nil },
		func(r *Submission) { r.Photo = []byte("not a photo") },
		func(r *Submission) { r.RequestID = "" },
		func(r *Submission) { r.TaskID = " " },
		func(r *Submission) { r.Question = strings.Repeat("题", 1025) },
	} {
		req := submission(t)
		change(&req)
		if _, job, err := s.Accept(family, req); err == nil || job != nil {
			t.Fatal("invalid submission created work")
		}
		if _, err := s.Current(family); !errors.Is(err, ErrNotFound) {
			t.Fatal("invalid submission left a snapshot")
		}
	}
}

func TestTaskCancel(t *testing.T) {
	for _, completed := range []bool{false, true} {
		t.Run(fmt.Sprint(completed), func(t *testing.T) {
			s := openTasks(t, t.TempDir())
			req := submission(t)
			task := acceptTask(t, s, family, req)
			if completed {
				if err := s.Complete(family, task.Ref, result("6"), nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Cancel(family, task.Ref); err != nil {
				t.Fatal(err)
			}
			if err := s.Complete(family, task.Ref, result("迟到"), nil); !errors.Is(err, ErrStale) {
				t.Fatalf("cancelled callback: %v", err)
			}
			if _, err := s.Claim(family, task.Ref); err == nil {
				t.Fatal("cancelled explanation was claimed")
			}
			dup, photo, err := s.Accept(family, req)
			if err != nil || len(photo) > 0 || dup.Status != Canceled {
				t.Fatalf("cancelled request restarted: %v", err)
			}
		})
	}
}

func TestTaskAnalysisState(t *testing.T) {
	for _, tc := range []struct {
		name    string
		result  Analysis
		failure error
		want    string
	}{
		{"retake", Analysis{Verdict: VerdictInsufficient, Reason: "看不清", Clarification: "请补拍"}, nil, Retake},
		{"failed", result("无效"), ErrVisionFailed, Failed},
		{"bad_answer", Analysis{}, nil, Failed},
		{"blank_answer", result("　\t"), nil, Failed},
		{"invisible_answer", result("\u200b"), nil, Failed},
		{"invalid_utf8", result("2\xff4"), nil, Failed},
		{"replacement_in_answer", result("2\ufffd4"), nil, Failed},
		{"invisible_question", Analysis{Verdict: VerdictInsufficient, Reason: "看不清", Clarification: "\u2060"}, nil, Failed},
		{"invisible_optional_answer", Analysis{Verdict: VerdictInsufficient, Answer: "\u200b", Reason: "看不清", Clarification: "请补拍"}, nil, Failed},
		{"unknown", Analysis{}, ErrVisionUnknown, Unknown},
		{"timeout", Analysis{}, context.DeadlineExceeded, Unknown},
		{"cancelled_transport", Analysis{}, context.Canceled, Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTasks(t, t.TempDir())
			req := submission(t)
			task := acceptTask(t, s, family, req)
			if err := s.Complete(family, task.Ref, tc.result, tc.failure); err != nil {
				t.Fatal(err)
			}
			got, photo, err := s.Accept(family, req)
			if err != nil || got.Status != tc.want || photo != nil {
				t.Fatalf("duplicate status=%q err=%v", got.Status, err)
			}
			claimed, err := s.Claim(family, task.Ref)
			if tc.want == Retake {
				if err != nil || claimed.Analysis.Clarification == "" {
					t.Fatal("lost clarification")
				}
			} else if err == nil || got.Analysis != (Analysis{}) {
				t.Fatal("unconfirmed answer became available")
			}
		})
	}
}

func TestTaskFollowUpAndPlayback(t *testing.T) {
	dir := t.TempDir()
	s := openTasks(t, dir)
	task := acceptTask(t, s, family, submission(t))
	if err := s.RecordPlayback(family, task.Ref, Played); err == nil {
		t.Fatal("pending task marked played")
	}
	if err := s.Complete(family, task.Ref, result("6"), nil); err != nil {
		t.Fatal(err)
	}
	for i := range 16 {
		if err := s.FollowUp(family, task.Ref, fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.FollowUp(family, task.Ref, strings.Repeat("题", 1025)); err == nil {
		t.Fatal("oversized question")
	}
	if _, err := s.Claim(family, task.Ref); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordPlayback(family, task.Ref, Started); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTasks(t, dir)
	got, err := s.Current(family)
	if err != nil || got.Playback != Started || len(got.FollowUps) != 12 || got.FollowUps[0] != "4" || got.FollowUps[11] != "15" {
		t.Fatalf("progress lost: %+v err=%v", got, err)
	}
	if _, err := s.Claim(family, task.Ref); err == nil {
		t.Fatal("replayed after restart")
	}
	if err := s.RecordPlayback(family, task.Ref, Played); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordPlayback(family, task.Ref, Started); err == nil {
		t.Fatal("downgraded receipt")
	}
	if got, err := s.Current(family); err != nil || got.Playback != Played {
		t.Fatal("lost final receipt")
	}
	if err := s.Cancel(family, task.Ref); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Current(family); err != nil || got.Playback != Played {
		t.Fatal("cancellation erased playback evidence")
	}
}

func TestTaskCanceledSessionCannotAdmit(t *testing.T) {
	s := openTasks(t, t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, photo, err := s.AcceptContext(ctx, family, submission(t)); !errors.Is(err, context.Canceled) || photo != nil {
		t.Fatal("expired session was admitted")
	}
	if _, err := s.Current(family); !errors.Is(err, ErrNotFound) {
		t.Fatal("stale photo persisted")
	}
}
