package homework

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"familyrobot/internal/recordstore"
)

func files(t *testing.T, dir, pattern string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestStoreScope(t *testing.T) {
	s := openTasks(t, t.TempDir())
	req := submission(t)
	a := Scope{Owner: "a:b", Device: "c"}
	first := acceptTask(t, s, a, req)
	for _, b := range []Scope{{Owner: "a", Device: "b:c"}, {Owner: "a:b", Device: "d"}, {Owner: "a:b@2", Device: "c"}} {
		if _, err := s.Current(b); !errors.Is(err, ErrNotFound) {
			t.Fatalf("read another scope: %v", err)
		}
		if _, err := s.Photo(b, first.Ref); err == nil {
			t.Fatal("cross-scope photo")
		}
		second := acceptTask(t, s, b, req)
		if err := s.Complete(b, first.Ref, result("跨域"), nil); err == nil {
			t.Fatal("cross-scope callback")
		}
		if err := s.Cancel(a, second.Ref); err == nil {
			t.Fatal("cross-scope cancellation")
		}
		if err := s.Clear(b); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Current(a); err != nil || got.Ref != first.Ref || got.Status != Pending {
			t.Fatal("cleared another scope")
		}
	}
	for _, scope := range []Scope{{Owner: "a"}, {Device: "b"}, {Owner: "\xff", Device: "b"}} {
		if _, job, err := s.Accept(scope, req); err == nil || job != nil {
			t.Fatal("accepted invalid authentication scope")
		}
	}
}

func TestStoreMissingPhotoProgress(t *testing.T) {
	dir := t.TempDir()
	s := openTasks(t, dir)
	task := acceptTask(t, s, family, submission(t))
	if err := s.Complete(family, task.Ref, result("private"), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(files(t, dir, "*.jpg")[0]); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Progress(family); err != nil || got.Ref != task.Ref || got.Status != Failed ||
		got.Analysis != (Analysis{}) || got.Question != "" || got.Playback != "" {
		t.Fatal("missing photo exposed material or lost recovery reference")
	}
	if got, err := s.Progress(Scope{Owner: "other", Device: family.Device}); !errors.Is(err, ErrNotFound) || got.Ref != (Ref{}) {
		t.Fatal("recovery reference crossed ownership")
	}
	if got, err := s.Current(family); !errors.Is(err, recordstore.ErrCorrupt) || got.Ref != (Ref{}) {
		t.Fatal("full task available without photo")
	}
	if _, err := s.Claim(family, task.Ref); !errors.Is(err, recordstore.ErrCorrupt) {
		t.Fatal("missing photo granted automatic playback")
	}
}

func TestStoreMissingCanceledPhoto(t *testing.T) {
	dir := t.TempDir()
	s := openTasks(t, dir)
	task := acceptTask(t, s, family, submission(t))
	if err := s.Cancel(family, task.Ref); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(files(t, dir, "*.jpg")[0]); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Progress(family); err != nil || got.Ref != task.Ref || got.Status != Canceled || got.PhotoID != "" {
		t.Fatal("missing photo hid cancellation from the next upload")
	}
}

func TestStoreClearAndReuse(t *testing.T) {
	dir := t.TempDir()
	s := openTasks(t, dir)
	req := submission(t)
	old := acceptTask(t, s, family, req)
	if err := s.Clear(family); err != nil {
		t.Fatal(err)
	}
	if len(files(t, dir, "*.jpg"))+len(files(t, dir, "*.json")) != 0 {
		t.Fatal("clear left study material")
	}
	if err := s.Complete(family, old.Ref, result("旧"), nil); err == nil {
		t.Fatal("deleted task resurrected")
	}
	fresh := acceptTask(t, s, family, req)
	if err := s.Complete(family, old.Ref, result("旧"), nil); err == nil {
		t.Fatal("old callback resurrected after ID and version reuse")
	}
	if got, err := s.Current(family); err != nil || got.Ref != fresh.Ref || got.Status != Pending {
		t.Fatal("reused task no longer pending")
	}
}

func TestStoreRestore(t *testing.T) {
	dir := t.TempDir()
	s := openTasks(t, dir)
	req := submission(t)
	old := acceptTask(t, s, family, req)
	b := Scope{Owner: family.Owner, Device: "mac"}
	ready := acceptTask(t, s, b, req)
	if err := s.Complete(b, ready.Ref, result("6"), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTasks(t, dir)
	for owner, want := range map[Scope]string{family: Unknown, b: Ready} {
		got, photo, err := s.Accept(owner, req)
		if err != nil || got.Status != want || photo != nil {
			t.Fatalf("restarted analysis: status=%s err=%v", got.Status, err)
		}
		if _, err := s.Claim(owner, got.Ref); err == nil {
			t.Fatal("automatic replay on restart")
		}
	}
	if err := s.Complete(family, old.Ref, result("迟到"), nil); err == nil {
		t.Fatal("old process completed unknown request")
	}
	got, err := s.Current(b)
	if err != nil || got.Analysis.Answer != "6" {
		t.Fatal("lost saved result")
	}
}

func TestStoreRestoreAnalysis(t *testing.T) {
	blank := result("")
	blank.Verdict = VerdictUnanswered
	retake := Analysis{Verdict: VerdictInsufficient, Reason: "看不清", Clarification: "请补拍"}
	broken := retake
	broken.Clarification = "请补\ufffd拍"
	for _, tc := range []struct {
		name, status, playback, revision string
		analysis                         Analysis
		want                             string
	}{
		{"invisible answer", Ready, waiting, OralCondition, result("\u200b"), Failed},
		{"broken clarification", Retake, claimed, OralCondition, broken, Failed},
		{"ready needs photo", Ready, Started, OralCondition, retake, Failed},
		{"retake has answer", Retake, Played, OralCondition, result("6"), Failed},
		{"ignored oral answer", Ready, waiting, OralBoth, blank, Failed},
		{"blank", Ready, Played, OralCondition, blank, Ready},
		{"retake", Retake, Started, OralBoth, retake, Retake},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s := openTasks(t, dir)
			base := acceptTask(t, s, family, submission(t))
			req := revision(base.Ref, "补充", tc.revision, "分成四组")
			if tc.revision == OralBoth {
				req.Question = "分成四组，我答每组六支"
			}
			task, photo, err := s.Accept(family, req)
			if err != nil || len(photo) == 0 {
				t.Fatal("missing revision photo", err)
			}
			key, _ := family.key()
			r, err := s.snapshot(key)
			if err != nil {
				t.Fatal(err)
			}
			// Simulate an older writer without using today's completion checks.
			r.Status, r.Playback, r.Analysis = tc.status, tc.playback, tc.analysis
			if err := s.save(r); err != nil {
				t.Fatal(err)
			}
			want := r.Task
			if tc.want == Failed {
				want.Status, want.Analysis = Failed, Analysis{}
				if tc.playback == waiting || tc.playback == claimed {
					want.Playback = Unknown
				}
			}
			check := func(label string, got Task, err error) {
				t.Helper()
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("%s: status=%q playback=%q verdict=%q err=%v", label, got.Status, got.Playback, got.Analysis.Verdict, err)
				}
			}
			got, err := s.Current(family)
			check("before close", got, err)
			if _, err := s.Claim(family, task.Ref); !errors.Is(err, ErrStale) {
				t.Error("claimed old explanation", err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = openTasks(t, dir)
			got, err = s.Current(family)
			check("reopened", got, err)
			got, err = s.Progress(family)
			check("progress", got, err)
			got, job, err := s.Accept(family, req)
			check("duplicate", got, err)
			if job != nil {
				t.Fatal("duplicate triggered a new analysis")
			}
			if tc.want != Failed {
				return
			}
			next, jpeg, err := s.Accept(family, revision(task.Ref, "重算", Recalculate, ""))
			if err != nil || next.Status != Pending || next.Version != task.Version+1 || next.PhotoID != task.PhotoID ||
				!bytes.Equal(jpeg, photo) || next.OralCondition != task.OralCondition || next.OralAnswer != task.OralAnswer {
				t.Fatal("recheck lost original material", err)
			}
			if err := s.Complete(family, next.Ref, result("6"), nil); err != nil {
				t.Fatal(err)
			}
			if fresh, err := s.Claim(family, next.Ref); err != nil || fresh.Status != Ready || fresh.Analysis != result("6") {
				t.Fatal("fresh result unavailable", err)
			}
		})
	}
}

func TestStorePhotoAndRetention(t *testing.T) {
	dir := t.TempDir()
	s := openTasks(t, dir)
	req := submission(t)
	req.TaskID, req.RequestID = "../../题", "a/b"
	req.Photo = append(req.Photo, []byte("private-comment")...)
	now := time.Now().Add(-time.Hour)
	s.now = func() time.Time { return now }
	first := acceptTask(t, s, family, req)
	req.Base, req.RequestID = first.Ref, "retake"
	current := acceptTask(t, s, family, req)
	want, err := NormalizePhoto(req.Photo)
	if err != nil {
		t.Fatal(err)
	}
	pics, snapshots := files(t, dir, "*.jpg"), files(t, dir, "*.json")
	if len(pics) != 1 || len(snapshots) != 1 {
		t.Fatalf("pictures=%d snapshots=%d", len(pics), len(snapshots))
	}
	for path, mode := range map[string]os.FileMode{dir: 0700, pics[0]: 0600, snapshots[0]: 0600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Fatal("non-private file")
		}
	}
	if b, err := os.ReadFile(pics[0]); err != nil || !bytes.Equal(b, want) {
		t.Fatal("did not save the normalized JPEG")
	}
	if b, err := os.ReadFile(snapshots[0]); err != nil || bytes.Contains(b, []byte("private-comment")) || bytes.Contains(b, []byte("/9j/")) {
		t.Fatal("raw photo in text snapshot")
	}
	if _, err := s.Photo(family, first.Ref); err == nil {
		t.Fatal("retrieved obsolete picture")
	}
	now = now.Add(7*24*time.Hour - time.Second)
	if b, err := s.Photo(family, current.Ref); err != nil || !bytes.Equal(b, want) {
		t.Fatal("lost photo too soon")
	}
	if err := s.Complete(family, current.Ref, result("6"), nil); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if err := s.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if len(files(t, dir, "*.jpg"))+len(files(t, dir, "*.json")) != 0 {
		t.Fatal("seven day cleanup did not remove all materials")
	}
	if _, err := s.Current(family); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired task: %v", err)
	}
}

func TestStoreRecoveryAndSafety(t *testing.T) {
	dir := t.TempDir()
	s := openTasks(t, dir)
	if other, err := Open(dir); err == nil {
		other.Close()
		t.Fatal("opened twice")
	}
	req := submission(t)
	task := acceptTask(t, s, family, req)
	path := files(t, dir, "*.jpg")[0]
	orphan := strings.Replace(path, task.Token, strings.Repeat("0", len(task.Token)), 1)
	if err := os.WriteFile(orphan, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTasks(t, dir)
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("did not remove orphan during recovery")
	}
	if err := os.WriteFile(path, []byte("wrong image"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Photo(family, task.Ref); !errors.Is(err, recordstore.ErrCorrupt) {
		t.Fatal("returned a substituted photo")
	}
	if raw, err := NormalizePhoto(req.Photo); err != nil || os.WriteFile(path, raw, 0600) != nil {
		t.Fatal("restore fixture")
	}
	if err := os.Rename(path, orphan); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(orphan, path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Photo(family, task.Ref); err == nil {
		t.Fatal("followed symbolic link to JPEG")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if other, err := Open(filepath.Join(link, "store")); err == nil {
		other.Close()
		t.Fatal("followed linked ancestor")
	}
}

func TestStoreReceiptFailure(t *testing.T) {
	dir := t.TempDir()
	s := openTasks(t, dir)
	req := submission(t)
	for i := range 8 {
		acceptTask(t, s, Scope{Owner: "family", Device: fmt.Sprint(i)}, req)
	}
	// recordstore enqueues this write successfully; only the receipt reports
	// that the store has no room for a ninth scope.
	if _, job, err := s.Accept(family, req); !errors.Is(err, recordstore.ErrTooManyDevices) || job != nil {
		t.Fatalf("failed save acknowledged: %v", err)
	}
	if len(files(t, dir, "*.jpg")) != 8 {
		t.Fatal("failed write left a photo")
	}
	if _, err := s.Current(family); !errors.Is(err, ErrNotFound) {
		t.Fatal("unsaved task appeared")
	}
}

func TestStoreMisfiledSnapshot(t *testing.T) {
	dir := t.TempDir()
	s := openTasks(t, dir)
	req := submission(t)
	acceptTask(t, s, family, req)
	a := files(t, dir, "*.json")[0]
	other := Scope{Owner: "other", Device: family.Device}
	acceptTask(t, s, other, req)
	data, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files(t, dir, "*.json") {
		if path != a {
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got, err := s.Current(other); !errors.Is(err, recordstore.ErrCorrupt) || got.TaskID != "" {
		t.Fatal("exposed a different scope's snapshot")
	}
}

func TestStoreAfterSnapshotExpiry(t *testing.T) {
	dir := t.TempDir()
	s := openTasks(t, dir)
	acceptTask(t, s, family, submission(t))
	key, err := family.key()
	if err != nil {
		t.Fatal(err)
	}
	// Simulate recordstore's independent retention sweep between calls.
	if err := s.records.Clear(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Current(family); !errors.Is(err, ErrNotFound) || len(files(t, dir, "*.jpg")) != 0 {
		t.Fatal("access after independent expiry left the photo")
	}
}

func TestStoreSweepIndependent(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%t", restart), func(t *testing.T) {
			dir := t.TempDir()
			s := openTasks(t, dir)
			req := submission(t)
			acceptTask(t, s, family, req)
			acceptTask(t, s, Scope{Owner: "other", Device: family.Device}, req)
			// ReadDir visits the bad photo first, then a scope with a blocked
			// orphan and a removable sibling, then a snapshot-less scope.
			pics := files(t, dir, "*.jpg")
			if err := os.Chmod(pics[0], 0644); err != nil {
				t.Fatal(err)
			}
			key := strings.Split(filepath.Base(pics[1]), "-")[0]
			blocked := filepath.Join(dir, key+"-"+strings.Repeat("0", 32)+".jpg")
			sibling := filepath.Join(dir, key+"-"+strings.Repeat("f", 32)+".jpg")
			last := filepath.Join(dir, strings.Repeat("f", 64)+"-"+strings.Repeat("1", 32)+".jpg")
			if err := os.Mkdir(blocked, 0700); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{filepath.Join(blocked, "occupied"), sibling, last} {
				if err := os.WriteFile(path, []byte("orphan"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var err error
			if restart {
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				var reopened *Store
				reopened, err = Open(dir)
				if reopened != nil {
					reopened.Close()
					t.Fatal("reopened with unsafe photos")
				}
			} else {
				err = s.Cleanup()
			}
			if !errors.Is(err, recordstore.ErrCorrupt) || !errors.Is(err, syscall.ENOTEMPTY) {
				t.Errorf("missing sweep failures: %v", err)
			}
			for _, path := range pics {
				if _, err := os.Stat(path); err != nil {
					t.Error("deleted a referenced photo")
				}
			}
			for _, path := range []string{sibling, last} {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("left removable photo: %s", filepath.Base(path))
				}
			}
		})
	}
}

func TestStoreRestoredPhotoAfterRestart(t *testing.T) {
	for _, state := range []string{Pending, waiting, claimed} {
		t.Run(state, func(t *testing.T) {
			dir := t.TempDir()
			s := openTasks(t, dir)
			req := submission(t)
			task := acceptTask(t, s, family, req)
			if state != Pending {
				if err := s.Complete(family, task.Ref, result("6"), nil); err != nil {
					t.Fatal(err)
				}
			}
			if state == claimed {
				if _, err := s.Claim(family, task.Ref); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			path := files(t, dir, "*.jpg")[0]
			if err := os.Rename(path, path+".missing"); err != nil {
				t.Fatal(err)
			}
			s = openTasks(t, dir)
			if err := os.Rename(path+".missing", path); err != nil {
				t.Fatal(err)
			}
			got, job, err := s.Accept(family, req)
			if err != nil || job != nil || got.Ref != task.Ref {
				t.Fatal("lost task or resumed analysis")
			}
			if state == Pending {
				if got.Status != Unknown || !errors.Is(s.Complete(family, task.Ref, result("迟到"), nil), ErrStale) {
					t.Fatal("restored pending request was live")
				}
			} else if got.Status != Ready || got.Playback != Unknown || got.Analysis.Answer != "6" {
				t.Fatal("restored stale playback or lost result")
			}
			if _, err := s.Claim(family, task.Ref); !errors.Is(err, ErrStale) {
				t.Fatal("restored automatic explanation")
			}
		})
	}
}

// Run real snapshot operations but inject an error at the durability boundary.
type faultySnapshots struct {
	snapshots
	unlink, saved bool
}

func (f *faultySnapshots) Clear(ctx context.Context, key string) error {
	if f.unlink {
		if err := f.snapshots.Clear(ctx, key); err != nil {
			return err
		}
	}
	return syscall.EIO
}

func (f *faultySnapshots) Save(key string, v recordstore.Snapshot) (<-chan error, error) {
	receipt, err := f.snapshots.Save(key, v)
	if err != nil {
		return nil, err
	}
	if err := <-receipt; err != nil {
		return nil, err
	}
	f.saved = true
	failed := make(chan error, 1)
	failed <- syscall.EIO
	close(failed)
	return failed, nil
}

func (f *faultySnapshots) Load(ctx context.Context, key string) (recordstore.Snapshot, error) {
	if f.saved {
		return recordstore.Snapshot{}, syscall.EIO
	}
	return f.snapshots.Load(ctx, key)
}

func TestStoreFailedClear(t *testing.T) {
	for _, unlink := range []bool{false, true} {
		t.Run(fmt.Sprintf("unlinked=%t", unlink), func(t *testing.T) {
			dir := t.TempDir()
			s := openTasks(t, dir)
			task := acceptTask(t, s, family, submission(t))
			s.records = &faultySnapshots{snapshots: s.records, unlink: unlink}
			if err := s.Clear(family); !errors.Is(err, syscall.EIO) {
				t.Fatal("lost clear failure")
			}
			if unlink {
				if len(files(t, dir, "*.jpg")) != 0 {
					t.Fatal("unlinked snapshot left an orphan")
				}
			} else if _, err := s.Photo(family, task.Ref); err != nil {
				t.Fatal("deleted a still-referenced photo")
			}
		})
	}
}

func TestStoreAmbiguousCommit(t *testing.T) {
	s := openTasks(t, t.TempDir())
	req := submission(t)
	working := s.records
	s.records = &faultySnapshots{snapshots: working}
	if _, job, err := s.Accept(family, req); !errors.Is(err, syscall.EIO) || job != nil {
		t.Fatal("granted analysis after commit and read failures")
	}
	s.records = working
	got, job, err := s.Accept(family, req)
	if err != nil || got.Status != Unknown || job != nil {
		t.Fatal("unissued request stayed live after recovery")
	}
	if _, err := s.Photo(family, got.Ref); err != nil {
		t.Fatal("lost committed photo")
	}
	if err := s.Complete(family, got.Ref, result("迟到"), nil); !errors.Is(err, ErrStale) {
		t.Fatal("accepted unissued result")
	}
}

type failSecondSave struct {
	snapshots
	saved bool
}

func (f *failSecondSave) Save(key string, v recordstore.Snapshot) (<-chan error, error) {
	if f.saved {
		return nil, syscall.EIO
	}
	f.saved = true
	return f.snapshots.Save(key, v)
}

func TestStoreFailedReplacement(t *testing.T) {
	dir := t.TempDir()
	s := openTasks(t, dir)
	req := submission(t)
	first := acceptTask(t, s, family, req)
	blocked := strings.Replace(files(t, dir, "*.jpg")[0], first.Token+".jpg", strings.Repeat("0", 32)+".jpg", 1)
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, "occupied"), []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	// Allow the snapshot switch, block cleanup, and fail any repair write.
	working := s.records
	s.records = &failSecondSave{snapshots: working}
	req.Base, req.RequestID = first.Ref, "乙"
	if _, job, err := s.Accept(family, req); !errors.Is(err, syscall.ENOTEMPTY) || job != nil {
		t.Fatal("granted analysis despite incomplete cleanup")
	}
	s.records = working
	got, job, err := s.Accept(family, req)
	if err != nil || got.RequestID != req.RequestID || got.Status != Unknown || job != nil {
		t.Fatal("inherited previous analysis authorization")
	}
}

func TestStoreCompletionFailureEndsPending(t *testing.T) {
	s := openTasks(t, t.TempDir())
	working := s.records
	req := submission(t)
	first := acceptTask(t, s, family, req)
	s.records = &failSecondSave{snapshots: working, saved: true}
	if err := s.Complete(family, first.Ref, result("6"), nil); !errors.Is(err, syscall.EIO) {
		t.Fatal("missing commit error", err)
	}
	s.records = working
	got, err := s.Current(family)
	if err != nil || got.Status != Unknown {
		t.Fatalf("orphaned task %q %v", got.Status, err)
	}
	got, jpeg, err := s.Accept(family, req)
	if err != nil || got.Status != Unknown || jpeg != nil {
		t.Fatalf("retry after write failure %q %v", got.Status, err)
	}
	req.RequestID = "new"
	req.Base = first.Ref
	second := acceptTask(t, s, family, req)
	s.records = &faultySnapshots{snapshots: working, saved: true}
	if err := s.Complete(family, first.Ref, result("late"), nil); !errors.Is(err, syscall.EIO) {
		t.Fatal("missing late read error")
	}
	s.records = working
	if err := s.Complete(family, second.Ref, result("6"), nil); err != nil {
		t.Fatal("stale error revoked new analysis", err)
	}
	if err := s.Complete(family, second.Ref, result("duplicate"), nil); !errors.Is(err, ErrStale) {
		t.Fatal("duplicate accepted")
	}
	if _, err := s.Claim(family, second.Ref); err != nil {
		t.Fatal("duplicate revoked valid result", err)
	}
}

func TestTabletHomeworkRetireOldScopes(t *testing.T) {
	dir := t.TempDir()
	s := openTasks(t, dir)
	for _, scope := range []Scope{{Owner: "other", Device: family.Device}, {Owner: family.Owner, Device: "old"}} {
		acceptTask(t, s, scope, submission(t))
	}
	if err := os.Remove(files(t, dir, "*.jpg")[0]); err != nil {
		t.Fatal(err)
	}
	current := acceptTask(t, s, family, submission(t))
	if err := s.ClearExcept(Scope{Owner: "bad"}); !errors.Is(err, ErrInvalidTask) || len(files(t, dir, "*.json")) != 3 {
		t.Fatal("invalid keep cleared scopes")
	}
	if err := s.ClearExcept(family); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Current(family); err != nil || got.Ref != current.Ref || len(files(t, dir, "*.json")) != 1 || len(files(t, dir, "*.jpg")) != 1 {
		t.Fatal("wrong scope retained")
	}
	if err := s.ClearExcept(Scope{}); err != nil || len(files(t, dir, "*.json")) != 0 || len(files(t, dir, "*.jpg")) != 0 {
		t.Fatal("revoked material retained")
	}
}
