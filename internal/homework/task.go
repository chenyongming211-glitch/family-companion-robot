package homework

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxPhotoBytes    = maxPhotoBytes
	MaxQuestionRunes = 1024

	Pending  = "pending"
	Ready    = "ready"
	Retake   = "retake"
	Failed   = "failed"
	Unknown  = "unknown"
	Canceled = "canceled"

	OralAnswer    = "oral_answer"
	OralCondition = "oral_condition"
	OralBoth      = "oral_both"
	Recalculate   = "recalculate"

	waiting = "waiting"
	claimed = "claimed"
	Started = "started"
	Played  = "played"
)

var (
	ErrInvalidPhoto = errInvalidPhoto
	ErrInvalidTask  = errors.New("invalid homework task")
	ErrStale        = errors.New("homework task is no longer current or eligible")
	ErrConflict     = errors.New("homework request ID already used")
)

// Scope must come from the authenticated session. Owner includes the
// authorization domain and binding generation, never a client-supplied ID.
type Scope struct {
	Owner, Device string
}

// Ref is server-issued. Token distinguishes a new task after clear or expiry
// even if every client ID and the version number happen to be reused.
type Ref struct {
	TaskID, RequestID string
	Version           uint64
	Token             string
}

type Submission struct {
	Base                        Ref // zero only when there is no current task
	TaskID, RequestID, Question string
	Photo                       []byte
	AfterCancel                 bool // The photo was selected against a canceled base.
	// Revision reuses the exact Base photo instead of accepting an upload.
	// Question then carries only the new utterance, never a model rewrite.
	Revision   string
	WasPending bool // The referenced analysis was in flight at speech onset.
}

type Task struct {
	Ref
	PhotoID                   string // Initial upload token, stable across revisions of the same photo.
	Question                  string
	OralAnswer, OralCondition string
	Status                    string
	Analysis                  Analysis
	FollowUps                 []string
	Playback                  string
}

func validID(id string) bool {
	return len(id) <= 256 && utf8.ValidString(id) && strings.TrimSpace(id) != ""
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (scope Scope) key() (string, error) {
	if !validID(scope.Owner) || !validID(scope.Device) {
		return "", ErrInvalidTask
	}
	data, _ := json.Marshal(scope)
	return digest(data), nil
}

// Accept returns a normalized JPEG to exactly one caller, after the photo
// and snapshot are durable. Only that caller should run analysis, outside
// the store lock. Repeating a current request returns its state and no JPEG.
func (s *Store) Accept(scope Scope, req Submission) (Task, []byte, error) {
	return s.AcceptContext(context.Background(), scope, req)
}

// AcceptContext ties admission, but not subsequent analysis, to a live session.
func (s *Store) AcceptContext(ctx context.Context, scope Scope, req Submission) (Task, []byte, error) {
	key, err := scope.key()
	if err != nil || !validID(req.TaskID) || !validID(req.RequestID) {
		return Task{}, nil, ErrInvalidTask
	}
	if !utf8.ValidString(req.Question) || utf8.RuneCountInString(req.Question) > MaxQuestionRunes {
		return Task{}, nil, ErrInvalidQuestion
	}
	source := req.Revision
	if source == "" {
		if len(req.Photo) == 0 || len(req.Photo) > maxPhotoBytes {
			return Task{}, nil, errInvalidPhoto
		}
		source = digest(req.Photo)
		if req.AfterCancel {
			source = "canceled_" + source
		}
	} else if req.TaskID != req.Base.TaskID || len(req.Photo) != 0 {
		return Task{}, nil, ErrInvalidTask
	}
	params, _ := json.Marshal([]any{req.TaskID, req.Base, req.Question, source})
	input := digest(params)

	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := s.snapshot(key)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Task{}, nil, err
	}
	if req.RequestID == old.RequestID {
		if old.Input != input {
			return Task{}, nil, ErrConflict
		}
		if err := s.readPhoto(old, io.Discard); err != nil {
			return Task{}, nil, err
		}
		return old.Task, nil, nil
	}
	if req.Base != old.Ref || req.AfterCancel != (old.Status == Canceled) {
		return Task{}, nil, ErrStale
	}
	task := Task{Question: req.Question, Status: Pending}
	if req.Revision != "" {
		if old.Status == Canceled {
			return Task{}, nil, ErrStale
		}
		// Carry only the original question and the latest utterance for
		// each role. A new upload never inherits these or an old result.
		task.Question = old.Question
		task.OralAnswer, task.OralCondition = old.OralAnswer, old.OralCondition
		switch req.Revision {
		case OralAnswer, OralCondition, OralBoth:
			if strings.TrimSpace(req.Question) == "" {
				return Task{}, nil, ErrInvalidQuestion
			}
			if req.Revision != OralCondition {
				task.OralAnswer = req.Question
			}
			if req.Revision != OralAnswer {
				task.OralCondition = req.Question
			}
		case Recalculate:
			if req.Question != "" {
				return Task{}, nil, ErrInvalidQuestion
			}
		default:
			return Task{}, nil, ErrInvalidTask
		}
		if (old.Status == Pending || req.WasPending) && task.OralAnswer == old.OralAnswer && task.OralCondition == old.OralCondition {
			if err := s.readPhoto(old, io.Discard); err != nil {
				return Task{}, nil, err
			}
			return old.Task, nil, nil
		}
	}

	// Keep only digests of superseded IDs, for at most the retention period.
	now := s.now()
	seen := old.Retired
	if seen == nil {
		seen = make(map[string]time.Time)
	}
	for id, at := range seen {
		if now.Sub(at) >= retention {
			delete(seen, id)
		}
	}
	if _, ok := seen[digest([]byte(req.RequestID))]; ok {
		return Task{}, nil, ErrConflict
	}
	if old.Version > 0 {
		if len(seen) >= 1024 {
			return Task{}, nil, ErrInvalidTask
		}
		seen[digest([]byte(old.RequestID))] = old.at
	}
	// Decode at most one picture at a time and only after duplicate checks.
	var photo []byte
	if req.Revision == "" {
		photo, err = NormalizePhoto(req.Photo)
	} else {
		var original bytes.Buffer
		err = s.readPhoto(old, &original)
		photo = original.Bytes()
		now = old.at // Voice corrections must not renew the photo's retention.
	}
	if err != nil {
		return Task{}, nil, err
	}
	if err := ctx.Err(); err != nil {
		return Task{}, nil, err
	}
	var token [16]byte
	rand.Read(token[:])
	task.Ref = Ref{TaskID: req.TaskID, RequestID: req.RequestID, Version: old.Version + 1, Token: hex.EncodeToString(token[:])}
	task.PhotoID = task.Token
	if req.Revision != "" {
		task.PhotoID = old.PhotoID
	}
	next := record{Task: task, Key: key, Input: input, PhotoDigest: digest(photo), Retired: seen, at: now}
	if err := s.install(next, photo); err != nil {
		return Task{}, nil, err
	}
	return task, photo, nil
}

// Complete records one provider outcome. Never persist provider error text.
func (s *Store) Complete(scope Scope, ref Ref, answer Analysis, failure error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.changeLocked(scope, ref, func(task *Task) error {
		if task.Status != Pending {
			return ErrStale
		}
		switch {
		case errors.Is(failure, ErrVisionUnknown), errors.Is(failure, context.Canceled), errors.Is(failure, context.DeadlineExceeded):
			task.Status = Unknown
		case failure != nil || !answer.valid():
			task.Status = Failed
		default:
			task.Status, task.Analysis, task.Playback = Ready, answer, waiting
			if answer.Verdict == VerdictInsufficient {
				task.Status = Retake
			}
		}
		return nil
	})
	// No worker remains after a failed completion. On recovery, a still
	// pending snapshot must read as unknown, without retrying the provider.
	if err != nil && !errors.Is(err, ErrStale) {
		if key, e := scope.key(); e == nil && s.issued[key] == ref.Token {
			delete(s.issued, key)
		}
	}
	return err
}

func (s *Store) Cancel(scope Scope, ref Ref) error {
	_, err := s.change(scope, ref, func(task *Task) error {
		task.Status = Canceled
		if task.Playback == waiting || task.Playback == claimed {
			task.Playback = ""
		}
		return nil
	})
	return err
}

func (s *Store) FollowUp(scope Scope, ref Ref, question string) error {
	if !utf8.ValidString(question) || strings.TrimSpace(question) == "" || utf8.RuneCountInString(question) > MaxQuestionRunes {
		return ErrInvalidQuestion
	}
	_, err := s.change(scope, ref, func(task *Task) error {
		if task.Status == Canceled {
			return ErrStale
		}
		task.FollowUps = append(task.FollowUps, question)
		if len(task.FollowUps) > 12 {
			task.FollowUps = task.FollowUps[len(task.FollowUps)-12:]
		}
		return nil
	})
	return err
}

// Claim reserves a single automatic explanation when the initiating session
// is idle. It is not evidence that audio started or was heard.
func (s *Store) Claim(scope Scope, ref Ref) (Task, error) {
	return s.change(scope, ref, func(task *Task) error {
		if task.Playback != waiting {
			return ErrStale
		}
		task.Playback = claimed
		return nil
	})
}

// RecordPlayback accepts evidence from the trusted playback path only.
func (s *Store) RecordPlayback(scope Scope, ref Ref, state string) error {
	_, err := s.change(scope, ref, func(task *Task) error {
		if task.Status == Canceled || (task.Playback != claimed && task.Playback != Started) {
			return ErrStale
		}
		if state != Started && state != Played && state != Unknown {
			return ErrInvalidTask
		}
		task.Playback = state
		return nil
	})
	return err
}
