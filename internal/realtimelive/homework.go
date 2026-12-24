package realtimelive

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"familyrobot/internal/homework"
)

var homeworkID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

type homeworkJob struct {
	ctx     context.Context
	scope   homework.Scope
	ref     homework.Ref
	session *Session // Only the initiating connection may announce this result.
}

// Each service owns one authorized device. One worker runs at most one provider
// call, retaining only the newest replacement while a canceled call unwinds.
type homeworkService struct {
	store   *homework.Store
	analyze func(context.Context, *homework.Store, homework.Scope, homework.Ref) (homework.Analysis, error)
	ctx     context.Context
	stop    context.CancelFunc
	done    chan struct{}
	jobs    chan homeworkJob
	speech  sync.WaitGroup                 // Finish playback evidence before closing the store.
	resolve func() (homework.Scope, error) // Tablet only. Never supplied by a request.
	binding *homework.Scope                // Last successfully reconciled tablet binding, under mu.
	mu      sync.Mutex                     // Order admission, cancel, delete and job replacement.
	cancel  context.CancelFunc
	stops   atomic.Uint64                // Cancel/delete boundary for uploads already in flight.
	pending atomic.Pointer[homework.Ref] // Capture whether the exact job was still running at VAD open.
}

func openHomework(cfg Config, dir string) (*homeworkService, error) {
	return startHomework(cfg, dir, cfg.HomeworkDevice != "", nil)
}

func startHomework(cfg Config, dir string, enabled bool, resolve func() (homework.Scope, error)) (*homeworkService, error) {
	h := &homeworkService{done: make(chan struct{}), resolve: resolve}
	if !enabled {
		// Keep retention running for an existing private archive without
		// creating a directory, enabling uploads or configuring a provider.
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			return nil, nil
		}
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			return nil, homework.ErrInvalidTask
		}
	} else {
		v, err := homework.NewVision(cfg.URL, cfg.Key)
		if err != nil {
			return nil, err
		}
		h.analyze = v.AnalyzeStored
		h.jobs = make(chan homeworkJob, 1)
	}
	store, err := homework.Open(dir)
	if err != nil {
		return nil, err
	}
	h.store = store
	h.ctx, h.stop = context.WithCancel(context.Background())
	if resolve != nil {
		h.refreshTabletLocked()
		h.speech.Add(1)
		go h.watchTablet()
	}
	go h.run()
	return h, nil
}

func (h *homeworkService) run() {
	defer close(h.done)
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-tick.C:
			if err := h.store.Cleanup(); err != nil {
				log.Print("homework_cleanup_failed")
			}
		case job := <-h.jobs:
			if job.ctx.Err() != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(job.ctx, 45*time.Second)
			var answer homework.Analysis
			var err error
			if h.authorized(job.scope) {
				answer, err = h.analyze(ctx, h.store, job.scope, job.ref)
			} else {
				err = context.Canceled
			}
			if !h.authorized(job.scope) {
				err = context.Canceled
			}
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			cancel()
			saveErr := h.store.Complete(job.scope, job.ref, answer, err)
			if active := h.pending.Load(); active != nil && *active == job.ref {
				h.pending.CompareAndSwap(active, nil)
			}
			if saveErr != nil {
				if !errors.Is(saveErr, homework.ErrStale) && !errors.Is(saveErr, homework.ErrNotFound) {
					log.Print("homework_result_save_failed")
				}
			} else if err == nil && job.session != nil && job.ctx.Err() == nil {
				// Sole producer. A newer result always retires its predecessor.
				select {
				case <-job.session.homeworkReady:
				default:
				}
				job.session.homeworkReady <- job
			}
		}
	}
}

func (h *homeworkService) close() error {
	h.stop()
	<-h.done
	h.speech.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.store.Close()
}

// Caller holds h.mu. Superseded work is canceled only after durable admission.
func (h *homeworkService) replace(scope homework.Scope, ref homework.Ref, session *Session) {
	if h.cancel != nil {
		h.cancel()
	}
	select {
	case <-h.jobs:
	default:
	}
	ctx, cancel := context.WithCancel(h.ctx)
	h.cancel = cancel
	h.pending.Store(&ref)
	if !session.homeworkPanel.Load() || session.homeworkReady == nil {
		session = nil
	}
	h.jobs <- homeworkJob{ctx, scope, ref, session}
}

func (s *Server) enableHomework(session *Session) bool {
	h := s.homework
	if session.rec.owner.ClientType == tabletClient {
		h = s.tabletHomework
		scope, err := h.resolve()
		if err != nil || scope.Device != session.rec.owner.DeviceID || scope.Device == "" || s.devices.RegisteredNativeMac(scope.Device) {
			return false
		}
		session.tabletScope = scope
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lease := s.leases[session.rec.owner.DeviceID]
	if s.stopping || lease == nil || lease.revoked || lease.conn != session.ws || session.ctx.Err() != nil {
		return false
	}
	lease.homework = session
	session.homeworkActive = func() bool {
		owner := session.rec.owner
		return s.activeHomeworkSession(owner.DeviceID, owner.SessionID) == session && h.authorized(session.tabletScope)
	}
	if session.voiceRoute == "C" && session.product != nil {
		session.homeworkReady = make(chan homeworkJob, 1)
		session.homeworkWake = make(chan struct{}, 1)
		h.speech.Add(1)
		session.spawn(func() {
			defer h.speech.Done()
			session.runHomework(h.store)
		})
	}
	return true
}

func (s *Server) homeworkSession(r *http.Request) (*Session, homework.Scope) {
	id := r.Header.Get("X-Device-ID")
	auth := r.Header.Get("Authorization")
	if id != s.cfg.HomeworkDevice || !strings.HasPrefix(auth, "Bearer ") || len(r.Header.Values("Origin")) != 0 ||
		len(r.Header.Values("Authorization")) != 1 || len(r.Header.Values("X-Device-ID")) != 1 || len(r.Header.Values("X-Session-ID")) != 1 {
		return nil, homework.Scope{}
	}
	device, err := s.devices.Authenticate(id, strings.TrimPrefix(auth, "Bearer "))
	if err != nil || device.ClientType != "mac_native" {
		return nil, homework.Scope{}
	}
	session := s.activeHomeworkSession(id, r.Header.Get("X-Session-ID"))
	if session == nil {
		return nil, homework.Scope{}
	}
	return session, homework.Scope{Owner: "mac_native:" + device.Digest, Device: device.ID}
}

func (s *Server) activeHomeworkSession(id, sessionID string) *Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	lease := s.leases[id]
	if s.stopping || s.clearing[id] || s.routeDisconnecting[id] || lease == nil || lease.revoked || lease.homework == nil ||
		lease.conn != lease.homework.ws || lease.homework.ctx.Err() != nil || lease.homework.rec.owner.SessionID != sessionID {
		return nil
	}
	return lease.homework
}

// Round-trip the complete server reference so a retry can still name the
// previous base after a successful replacement (including lost responses).
func homeworkRef(ref homework.Ref) string {
	data, _ := json.Marshal(ref)
	return base64.RawURLEncoding.EncodeToString(data)
}

func (s *Server) serveHomework(w http.ResponseWriter, r *http.Request, h *homeworkService) {
	w.Header().Set("Cache-Control", "no-store")
	out, status := s.homeworkRequest(w, r, h)
	if status != http.StatusOK {
		if r.ContentLength != 0 {
			// Do not drain an unauthorized or busy upload for connection reuse.
			w.Header().Set("Connection", "close")
			http.NewResponseController(w).SetReadDeadline(time.Now())
		}
		w.WriteHeader(status)
		return
	}
	respond(w, status, out)
}

func homeworkReceipt(task homework.Task) map[string]any {
	if task.Status == "" {
		return map[string]any{"status": "empty"}
	}
	out := map[string]any{"status": task.Status, "task_id": task.TaskID, "request_id": task.RequestID, "version": task.Version, "ref": homeworkRef(task.Ref)}
	if task.PhotoID != "" {
		out["photo_id"] = task.PhotoID
	}
	if task.OralAnswer != "" {
		out["answer_source"] = "oral"
	}
	if task.OralCondition != "" {
		out["oral_condition"] = true
	}
	if task.Status == homework.Ready || task.Status == homework.Retake {
		out["verdict"] = task.Analysis.Verdict
		if task.Analysis.Hint != "" {
			out["hint"] = task.Analysis.Hint
		}
		if task.Analysis.Clarification != "" {
			out["clarification"] = task.Analysis.Clarification
		}
	}
	return out
}

func (s *Server) homeworkRequest(w http.ResponseWriter, r *http.Request, h *homeworkService) (map[string]any, int) {
	identify, path := s.homeworkSession, "/homework"
	if h.resolve != nil {
		identify, path = s.tabletHomeworkSession, "/tablet/homework"
	}
	stops := h.stops.Load()
	session, scope := identify(r)
	if session == nil {
		return nil, 403
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" {
		return nil, 400
	}
	upload := r.Method == "POST" && r.URL.Path == path
	if r.Method != "POST" && (r.URL.Path != path || (r.Method != "GET" && r.Method != "DELETE")) {
		return nil, 405
	}
	if !upload && r.ContentLength != 0 {
		return nil, 400
	}

	var req homework.Submission
	if bases := r.Header.Values("X-Homework-Base"); len(bases) > 0 {
		if len(bases) != 1 || len(bases[0]) > 2048 {
			return nil, 409
		}
		// Cancellation keeps the stored ref for playback receipts. Uploads
		// also bind the state observed when the child selected a photo.
		base := bases[0]
		if upload {
			base, req.AfterCancel = strings.CutPrefix(base, "canceled_")
		}
		raw, err := base64.RawURLEncoding.DecodeString(base)
		if err != nil || json.Unmarshal(raw, &req.Base) != nil || req.Base.Token == "" || homeworkRef(req.Base) != base {
			return nil, 409
		}
	}
	if upload {
		req.TaskID = r.Header.Get("X-Homework-Task")
		req.RequestID = r.Header.Get("X-Homework-Request")
		if len(r.Header.Values("X-Homework-Task")) != 1 || len(r.Header.Values("X-Homework-Request")) != 1 ||
			!homeworkID.MatchString(req.TaskID) || !homeworkID.MatchString(req.RequestID) {
			return nil, 400
		}
		if !s.homeworkUpload.TryLock() {
			return nil, 429
		}
		defer s.homeworkUpload.Unlock()
		var status int
		req.Photo, status = readHomeworkPhoto(w, r)
		if status != 200 {
			return nil, status
		}
	}
	// Re-check the original lease after slow input and any wait for another
	// mutation. Neither the voice session nor the server lock covers disk I/O.
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.resolve != nil && (!h.refreshTabletLocked() || *h.binding != scope) {
		return nil, 403
	}
	if current, _ := identify(r); current != session {
		return nil, 403
	}
	if upload {
		// A retry with no base would look brand new after DELETE. Also
		// reject a replacement still uploading when the user canceled.
		if stops != h.stops.Load() {
			return nil, 409
		}
		task, err := h.accept(session.ctx, session, scope, req)
		switch {
		case errors.Is(err, homework.ErrStale), errors.Is(err, homework.ErrConflict):
			return nil, 409
		case errors.Is(err, homework.ErrInvalidPhoto), errors.Is(err, homework.ErrInvalidTask):
			return nil, 400
		case errors.Is(err, context.Canceled):
			return nil, 403
		case err != nil:
			return nil, 503
		}
		return homeworkReceipt(task), 200
	}
	if r.Method == "GET" {
		task, err := h.store.Progress(scope)
		if err != nil && !errors.Is(err, homework.ErrNotFound) {
			session.bindHomework(h, scope, homework.Task{})
			return nil, 503
		}
		if h.resolve != nil && !session.homeworkActive() {
			return nil, 403
		}
		// The panel always starts with a read. Older clients share
		// the device registration but never open this UI.
		session.homeworkPanel.Store(true)
		// Progress keeps the ref of a missing photo for panel recovery.
		// Only a real analysis failure still has an eligible snapshot.
		current := task
		out := homeworkReceipt(task)
		if task.Status == homework.Failed {
			current, err = h.store.Current(scope)
			if err == nil && session.homeworkReady != nil && current.Status == homework.Failed &&
				current.Ref == task.Ref && current.PhotoID != "" && current.PhotoID == task.PhotoID {
				out["voice_retry"] = true
			}
		}
		session.bindHomework(h, scope, current)
		return out, 200
	}
	task, err := h.stopCurrent(session, scope, req.Base, r.Method == "DELETE")
	if errors.Is(err, homework.ErrStale) || errors.Is(err, homework.ErrNotFound) {
		return nil, 409
	}
	if err != nil {
		return nil, 503
	}
	return homeworkReceipt(task), 200
}

// HTTP uploads and private spoken revisions share one durable admission and
// one worker. Caller holds h.mu. No Session lock during store operations.
func (h *homeworkService) accept(ctx context.Context, session *Session, scope homework.Scope, req homework.Submission) (homework.Task, error) {
	task, jpeg, err := h.store.AcceptContext(ctx, scope, req)
	if err != nil {
		if errors.Is(err, homework.ErrStale) || errors.Is(err, homework.ErrConflict) || errors.Is(err, homework.ErrInvalidPhoto) ||
			errors.Is(err, homework.ErrInvalidTask) || errors.Is(err, homework.ErrInvalidQuestion) || errors.Is(err, context.Canceled) {
			return homework.Task{}, err
		}
		// A snapshot can commit before directory sync or pruning fails.
		// Keep the old job only if its original base is still provable.
		if current, check := h.store.Current(scope); check != nil || current.Ref != req.Base {
			if h.cancel != nil {
				h.cancel()
			}
			session.bindHomework(h, scope, homework.Task{})
		}
		return homework.Task{}, err
	}
	if h.resolve != nil && !h.authorized(scope) {
		// The snapshot may already be durable. A temporary authority error
		// must not leave a new task pending forever without a worker.
		if jpeg != nil {
			if h.cancel != nil {
				h.cancel()
			}
			h.pending.Store(nil)
			session.bindHomework(h, scope, homework.Task{})
			if err := h.store.Complete(scope, task.Ref, homework.Analysis{}, context.Canceled); err != nil {
				log.Print("homework_result_save_failed")
			}
		}
		h.refreshTabletLocked()
		return homework.Task{}, context.Canceled
	}
	session.bindHomework(h, scope, task)
	if jpeg != nil {
		h.replace(scope, task.Ref, session)
	}
	return task, nil
}

// HTTP and an explicit voice cancellation share the same durable boundary.
// Caller holds h.mu.
func (h *homeworkService) stopCurrent(session *Session, scope homework.Scope, ref homework.Ref, clear bool) (homework.Task, error) {
	var task homework.Task
	var err error
	if clear {
		err = h.store.ClearCurrent(scope, ref)
	} else {
		err = h.store.Cancel(scope, ref)
		task = homework.Task{Ref: ref, Status: homework.Canceled}
	}
	if errors.Is(err, homework.ErrStale) || errors.Is(err, homework.ErrNotFound) {
		return homework.Task{}, err
	}
	h.stops.Add(1)
	// A failed cleanup does not prove the snapshot survived DELETE.
	if h.cancel != nil {
		h.cancel()
	}
	session.bindHomework(h, scope, task)
	return task, err
}

func readHomeworkPhoto(w http.ResponseWriter, r *http.Request) ([]byte, int) {
	kind := r.Header.Get("Content-Type")
	if len(r.Header.Values("Content-Type")) != 1 || (kind != "image/jpeg" && kind != "image/png") || len(r.Header.Values("Content-Encoding")) != 0 {
		return nil, 415
	}
	if r.ContentLength > homework.MaxPhotoBytes {
		return nil, 413
	}
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		return nil, 503
	}
	defer controller.SetReadDeadline(time.Time{})
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, homework.MaxPhotoBytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, 413
	case os.IsTimeout(err):
		return nil, 408
	case err != nil || len(raw) == 0:
		return nil, 400
	case http.DetectContentType(raw) != kind:
		return nil, 415
	}
	return raw, 200
}
