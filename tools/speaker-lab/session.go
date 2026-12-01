//go:build linux

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"time"

	"familyrobot/internal/speaker"
)

const sessionMaxSamples = 64000

// sessionEvent deliberately excludes audio, features, paths and identity fields.
type sessionEvent struct {
	Event      string `json:"event"`
	ID         uint64 `json:"id,omitempty"`
	Label      string `json:"label,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Evidence   string `json:"evidence"`
	Reason     string `json:"reason,omitempty"`
}

type sessionOptions struct {
	realtime bool
	validate func(string, string) error
	extract  func(context.Context, requestHeader, []byte) ([]float32, error)
	lifetime time.Duration // 0 follows the parent context; positive bounds the session.
	maxClips int           // 0 processes clips until the session ends.
	start    func(context.Context, string, string) (*workerProcess, error)
}

// sessionExtractor owns one worker for the whole session. Reusing it avoids
// re-forking and re-validating the model for every clip. A failed request
// retires the worker and gives up on that clip only; the next clip starts a
// fresh worker, and consecutive failures end the session so a broken helper
// cannot spin. The tracker lives in the session and survives worker restarts.
type sessionExtractor struct {
	model, sha string
	start      func(context.Context, string, string) (*workerProcess, error)
	w          *workerProcess
	failures   int
}

const maxConsecutiveWorkerFailures = 3

var errClipUnavailable = errors.New("session_clip_unavailable")

// warm ensures the session owns a running worker, starting one when needed.
func (e *sessionExtractor) warm(ctx context.Context) error {
	if e.w != nil {
		return nil
	}
	w, err := e.start(ctx, e.model, e.sha)
	if err != nil {
		e.failures++
		if e.failures >= maxConsecutiveWorkerFailures {
			return errWorker
		}
		return errClipUnavailable
	}
	e.w = w
	return nil
}

func (e *sessionExtractor) extract(ctx context.Context, h requestHeader, pcm []byte) ([]float32, error) {
	if err := e.warm(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, errWorker
		}
		return nil, err
	}
	v, _, err := e.w.request(ctx, h, pcm)
	if err == nil {
		e.failures = 0
		return v, nil
	}
	if errors.Is(err, errUnavailable) {
		// The worker answered but could not extract a vector; its connection is
		// still healthy, so only this clip is uncertain.
		return nil, errClipUnavailable
	}
	// Worker I/O failed: retire it, fail this clip, and let the next clip start
	// a fresh worker instead of ending the whole session.
	e.w.Close()
	e.w = nil
	e.failures++
	if e.failures >= maxConsecutiveWorkerFailures {
		return nil, errWorker
	}
	return nil, errClipUnavailable
}

// forgetFailures clears the consecutive-failure budget after a best-effort
// prewarm, so a worker that never started still gets maxConsecutiveWorkerFailures
// clips before the session ends.
func (e *sessionExtractor) forgetFailures() { e.failures = 0 }

func (e *sessionExtractor) close() {
	if e.w != nil {
		e.w.Close()
		e.w = nil
	}
}

// runSession owns input. Cancellation closes it to interrupt a partial frame or
// idle read; no goroutine is left blocked on a caller-owned global stdin.
func runSession(parent context.Context, input io.ReadCloser, out io.Writer, model, sha string, declared bool, opt sessionOptions) error {
	defer input.Close()
	if !declared || !shaPattern.MatchString(sha) {
		return errProtocol
	}
	if opt.validate == nil {
		opt.validate = validateModel
	}
	if opt.validate(model, sha) != nil {
		return errModel
	}
	if opt.lifetime < 0 || opt.maxClips < 0 {
		return errProtocol
	}
	ctx := parent
	var cancel context.CancelFunc
	if opt.lifetime > 0 {
		ctx, cancel = context.WithTimeout(parent, opt.lifetime)
		defer cancel()
	}
	interrupt := context.AfterFunc(ctx, func() { _ = input.Close() })
	defer interrupt()
	if ctx.Err() != nil {
		return errWorker
	}
	scope, evidence, maxClipSamples := "manual-test", "user_declared_test", uint64(sessionMaxSamples)
	if opt.realtime {
		scope, evidence, maxClipSamples = "realtime-test", "turn_taking_test", 8*sampleRate
	}
	encode := func(event string, id uint64, label string, duration int64, reason string, score float64) error {
		fields := map[string]any{"event": event, "evidence": evidence}
		if event == "observation" {
			fields["id"] = id
			fields["label"] = label
			fields["duration_ms"] = duration
			if opt.realtime {
				fields["reason"] = reason
				// The best cosine against existing templates, rounded so the
				// frame stays bounded. It is diagnostic only: no vector, no
				// audio, no identity crosses this boundary.
				if math.IsNaN(score) || math.IsInf(score, 0) {
					score = 0
				}
				fields["score"] = math.Round(score*1000) / 1000
			}
		}
		return json.NewEncoder(out).Encode(fields)
	}
	var owned *sessionExtractor
	if opt.extract == nil {
		owned = &sessionExtractor{model: model, sha: sha, start: opt.start}
		if owned.start == nil {
			owned.start = startWorker
		}
		opt.extract = owned.extract
		defer owned.close()
	}
	if owned != nil {
		// Warm the inference worker before announcing ready so the first clip
		// never pays the model load inside the observer's request budget. A
		// failed warm is not fatal and does not consume a strike: the three
		// consecutive failures that end the session are reserved for clips, so
		// a worker that is broken from the start still gets three clips.
		_ = owned.warm(ctx)
		owned.forgetFailures()
		if ctx.Err() != nil {
			return errWorker
		}
	}
	if err := encode("ready", 0, "", 0, "", 0); err != nil {
		return err
	}
	var tracker *speaker.Tracker
	defer func() {
		if tracker != nil {
			tracker.Close()
		}
		_ = encode("closed", 0, "", 0, "", 0)
	}()
	reader := bufio.NewReaderSize(input, maxHeaderBytes+4)
	var first requestHeader
	var lastID, end uint64
	for count := 0; opt.maxClips == 0 || count < opt.maxClips; count++ {
		if _, err := reader.Peek(1); err != nil {
			if err == io.EOF && ctx.Err() == nil {
				return nil
			}
			return errProtocol
		}
		h, pcm, err := readRequest(reader, sha)
		if err != nil {
			clear(pcm)
			return errProtocol
		}
		invalidStart := h.Start != end
		if opt.realtime {
			invalidStart = count > 0 && h.Start < end
		}
		if ctx.Err() != nil || h.Scope != scope || h.End-h.Start > maxClipSamples || h.ID <= lastID || invalidStart || count > 0 && (h.Session != first.Session || h.Generation != first.Generation) {
			clear(pcm)
			return errProtocol
		}
		if count == 0 {
			first = h
		}
		lastID, end = h.ID, h.End
		label, reason, score := "uncertain", "match_uncertain", float64(0)
		qualitySamples := minQualitySamples
		if opt.realtime {
			qualitySamples = anchorCandidateSamples
		}
		quality := qualityReasonAt(pcm, qualitySamples)
		if quality == "qualified" {
			v, err := opt.extract(ctx, h, pcm)
			clear(pcm)
			if ctx.Err() != nil {
				clear(v)
				return errWorker
			}
			switch {
			case errors.Is(err, errClipUnavailable):
				// One failed clip must not end the session: report it as
				// uncertain and keep serving the following clips.
				clear(v)
				reason = "worker_unavailable"
			case err != nil:
				clear(v)
				return errWorker
			case !validVector(v, len(v)):
				clear(v)
				return errProtocol
			default:
				scope := speaker.Scope{SessionID: first.Session, StreamGeneration: first.Generation, ModelRevision: sha}
				if tracker == nil {
					tracker, err = speaker.NewTracker(speaker.Config{Scope: scope, Dimension: len(v), MinSamples: int64(qualitySamples), MatchThreshold: .682987, NewSpeakerThreshold: .622530, Margin: .030229, MaxSpeakers: 8})
					if err != nil {
						clear(v)
						return errProtocol
					}
				}
				result, err := tracker.Observe(speaker.Observation{Scope: scope, StartSample: int64(h.Start), EndSample: int64(h.End), Embedding: v, SingleSpeaker: true, Complete: true})
				clear(v)
				if err != nil {
					return errProtocol
				}
				score = result.BestScore
				if result.State == speaker.StateTemporary {
					label = result.Label
					reason = "candidate"
				} else {
					label = string(result.State)
					if result.State == speaker.StateUnknown {
						reason = "capacity"
					}
				}
			}
		} else {
			clear(pcm)
			reason = "low_energy"
			if quality == "short" {
				reason = "too_short"
			}
		}
		if ctx.Err() != nil {
			return errWorker
		}
		if err := encode("observation", h.ID, label, int64((h.End-h.Start)*1000/sampleRate), reason, score); err != nil {
			return err
		}
	}
	return nil
}
