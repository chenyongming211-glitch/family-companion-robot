package homework

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"

	"familyrobot/internal/recordstore"
)

const retention = 7 * 24 * time.Hour

var (
	ErrNotFound = recordstore.ErrNotFound
	photoName   = regexp.MustCompile(`^([a-f0-9]{64})-[a-f0-9]{32}\.jpg$`)
)

type record struct {
	Task
	Key, Input, PhotoDigest string
	Retired                 map[string]time.Time
	at                      time.Time // snapshot timestamp, fixed at admission
}

func (r record) name() string { return r.Key + "-" + r.Token + ".jpg" }

type snapshots interface {
	Load(context.Context, string) (recordstore.Snapshot, error)
	Save(string, recordstore.Snapshot) (<-chan error, error)
	Clear(context.Context, string) error
	ClearExcept(string) error
	Close(context.Context) error
}

// Store serializes local state changes only. recordstore owns the directory
// lock and the bounded text snapshots; each scope has one separate JPEG.
type Store struct {
	mu      sync.Mutex
	dir     string
	records snapshots
	issued  map[string]string // scope key -> analysis token granted by this process
	now     func() time.Time
}

// Open requires a dedicated private directory.
func Open(dir string) (*Store, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" {
		return nil, ErrInvalidTask
	}
	for p := dir; p != "/"; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, ErrInvalidTask
		}
	}
	records, err := recordstore.Open(recordstore.Options{Directory: dir, Retention: retention})
	if err != nil {
		return nil, err
	}
	s := &Store{dir: dir, records: records, issued: make(map[string]string), now: time.Now}
	if err := s.Cleanup(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records.Close(context.Background())
}

// Read and validate the owning snapshot independently of the JPEG. A lost
// photo must not prevent an authorized deletion or replacement.
func (s *Store) snapshot(key string) (record, error) {
	v, err := s.records.Load(context.Background(), key)
	if errors.Is(err, ErrNotFound) {
		// The text store's own retention sweep can run between calls.
		delete(s.issued, key)
		if err := s.prune(key, ""); err != nil {
			return record{}, err
		}
	}
	if err != nil {
		return record{}, err
	}
	if s.now().Sub(v.UpdatedAt) >= retention {
		if err := s.clear(key); err != nil {
			return record{}, err
		}
		return record{}, ErrNotFound
	}
	var r record
	if json.Unmarshal(v.Data, &r) != nil || r.Key != key || !photoName.MatchString(r.name()) {
		return record{}, recordstore.ErrCorrupt
	}
	r.at = v.UpdatedAt
	// Older snapshots may contain explanations that no longer pass validation.
	// Keep the original material available for an explicit recheck.
	if r.Status == Ready || r.Status == Retake {
		a := r.Analysis
		if !a.valid() || (r.Status == Retake) != (a.Verdict == VerdictInsufficient) ||
			(r.OralAnswer != "" && a.Verdict == VerdictUnanswered) {
			r.Status, r.Analysis = Failed, Analysis{}
		}
	}
	// Never infer a live job or automatic delivery from disk alone. This
	// also covers late-restored photos and ambiguous admission failures.
	if s.issued[key] != r.Token || r.Status == Failed {
		if r.Status == Pending {
			r.Status = Unknown
		}
		if r.Playback == waiting || r.Playback == claimed {
			r.Playback = Unknown
		}
	}
	return r, nil
}

func (s *Store) checkPhoto(r record) error {
	info, err := os.Lstat(filepath.Join(s.dir, r.name()))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() <= 0 || info.Size() > maxPhotoBytes {
		return recordstore.ErrCorrupt
	}
	return nil
}

func (s *Store) load(key string) (record, error) {
	r, err := s.snapshot(key)
	if err != nil {
		return record{}, err
	}
	if err := s.checkPhoto(r); err != nil {
		return record{}, err
	}
	return r, nil
}

func (s *Store) save(r record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	receipt, err := s.records.Save(r.Key, recordstore.Snapshot{Version: 1, UpdatedAt: r.at, Data: data})
	if err != nil {
		return err
	}
	return <-receipt
}

func (s *Store) syncDir() error {
	dir, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// The existing JPEG remains valid until the snapshot switches to a new
// immutable name. An interrupted write leaves only an unreferenced photo.
func (s *Store) install(r record, photo []byte) error {
	path := filepath.Join(s.dir, r.name())
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(photo)
	if err = errors.Join(err, f.Sync(), f.Close(), s.syncDir()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	if err = s.save(r); err != nil {
		// A directory sync failure can follow a successful snapshot rename.
		// Never delete the JPEG now referenced by that snapshot.
		current, readErr := s.load(r.Key)
		if errors.Is(readErr, ErrNotFound) {
			return err
		}
		if readErr != nil {
			return errors.Join(err, readErr)
		}
		return errors.Join(err, s.prune(r.Key, current.name()))
	}
	if err := s.prune(r.Key, r.name()); err != nil {
		return err
	}
	s.issued[r.Key] = r.Token
	return nil
}

func (s *Store) Current(scope Scope) (Task, error) {
	return s.current(scope, false)
}

// Progress lets the authenticated client clear or replace a lost photo
// after reconnecting. Never use it to authorize analysis or playback.
func (s *Store) Progress(scope Scope) (Task, error) {
	return s.current(scope, true)
}

func (s *Store) current(scope Scope, allowRecovery bool) (Task, error) {
	key, err := scope.key()
	if err != nil {
		return Task{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.snapshot(key)
	if err != nil {
		return Task{}, err
	}
	// A same-size substitution must not keep a stale hint on the panel
	// or activate a voice topic. Stream the digest without retaining a JPEG.
	if err = s.readPhoto(r, io.Discard); err != nil {
		if allowRecovery {
			if r.Status == Canceled {
				return Task{Ref: r.Ref, Status: Canceled}, nil
			}
			return Task{Ref: r.Ref, Status: Failed}, nil
		}
		return Task{}, err
	}
	return r.Task, nil
}

func (s *Store) match(scope Scope, ref Ref, dst io.Writer) (record, error) {
	key, err := scope.key()
	if err != nil {
		return record{}, err
	}
	r, err := s.snapshot(key)
	if err != nil {
		return record{}, err
	}
	if r.Ref != ref {
		return record{}, ErrStale
	}
	if err := s.readPhoto(r, dst); err != nil {
		return record{}, err
	}
	return r, nil
}

func (s *Store) Photo(scope Scope, ref Ref) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var photo bytes.Buffer
	if _, err := s.match(scope, ref, &photo); err != nil {
		return nil, err
	}
	return photo.Bytes(), nil
}

func (s *Store) readPhoto(r record, dst io.Writer) error {
	if err := s.checkPhoto(r); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, r.name()), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(hash, dst), io.LimitReader(f, maxPhotoBytes+1))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if n > maxPhotoBytes || hex.EncodeToString(hash.Sum(nil)) != r.PhotoDigest {
		return recordstore.ErrCorrupt
	}
	return nil
}

func (s *Store) change(scope Scope, ref Ref, update func(*Task) error) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changeLocked(scope, ref, update)
}

func (s *Store) changeLocked(scope Scope, ref Ref, update func(*Task) error) (Task, error) {
	r, err := s.match(scope, ref, io.Discard)
	if err != nil {
		return Task{}, err
	}
	if err := update(&r.Task); err != nil {
		return Task{}, err
	}
	if err := s.save(r); err != nil {
		return Task{}, err
	}
	return r.Task, nil
}

// ClearCurrent binds deletion to the exact snapshot even if its JPEG is gone.
func (s *Store) ClearCurrent(scope Scope, ref Ref) error {
	key, err := scope.key()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.snapshot(key)
	if err != nil {
		return err
	}
	if r.Ref != ref {
		return ErrStale
	}
	return s.clear(key)
}

// Clear removes a scope's snapshot and all its photos, including orphans.
func (s *Store) Clear(scope Scope) error {
	key, err := scope.key()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clear(key)
}

func (s *Store) clear(key string) error {
	ctx := context.Background()
	err := s.records.Clear(ctx, key)
	if errors.Is(err, ErrNotFound) {
		err = nil
	} else if err != nil {
		// A failed sync can follow a successful unlink. Delete photos only
		// when we can confirm that no snapshot still references them.
		if _, check := s.records.Load(ctx, key); !errors.Is(check, ErrNotFound) {
			return errors.Join(err, check)
		}
	}
	delete(s.issued, key)
	return errors.Join(err, s.prune(key, ""))
}

func (s *Store) prune(key, keep string) error {
	files, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	changed := false
	var failures []error
	for _, f := range files {
		m := photoName.FindStringSubmatch(f.Name())
		if m != nil && m[1] == key && f.Name() != keep {
			if err := os.Remove(filepath.Join(s.dir, f.Name())); err != nil {
				failures = append(failures, err)
				continue
			}
			changed = true
		}
	}
	if changed {
		failures = append(failures, s.syncDir())
	}
	return errors.Join(failures...)
}

// Cleanup should also be called periodically by the service during idle time.
func (s *Store) Cleanup() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	files, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var failures []error
	for _, f := range files {
		m := photoName.FindStringSubmatch(f.Name())
		if m == nil || seen[m[1]] {
			continue
		}
		key := m[1]
		seen[key] = true
		r, err := s.load(key)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			failures = append(failures, err)
			continue
		}
		failures = append(failures, s.prune(key, r.name()))
	}
	return errors.Join(failures...)
}

// ClearExcept is for a dedicated single-binding archive. A zero scope
// means revocation. Retire text even if a photo was independently lost.
func (s *Store) ClearExcept(scope Scope) error {
	var keep string
	if scope != (Scope{}) {
		key, err := scope.key()
		if err != nil {
			return err
		}
		keep = key
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.records.ClearExcept(keep); err != nil {
		return err
	}
	for key := range s.issued {
		if key != keep {
			delete(s.issued, key)
		}
	}
	files, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	var failures []error
	for _, f := range files {
		if m := photoName.FindStringSubmatch(f.Name()); m != nil && m[1] != keep {
			failures = append(failures, os.Remove(filepath.Join(s.dir, f.Name())))
		}
	}
	if len(failures) > 0 {
		failures = append(failures, s.syncDir())
	}
	return errors.Join(failures...)
}
