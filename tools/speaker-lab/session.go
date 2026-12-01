//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"path/filepath"
	"time"

	"familyrobot/internal/speaker"
)

const sessionMaxSamples = 64000
const (
	maxRefPCMBytes = 30 * sampleRate * 2
	maxRefWAVBytes = maxRefPCMBytes + 65536
	refChunkBytes  = 6 * sampleRate * 2
)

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
	refWAV   string
	validate func(string, string) error
	extract  func(context.Context, requestHeader, []byte) ([]float32, error)
	lifetime time.Duration // 0 follows the parent context; positive bounds the session.
	maxClips int           // 0 processes clips until the session ends.
	start    func(context.Context, string, string) (*workerProcess, error)
}

type diagnosticScores struct {
	best    float64
	anc     float64
	hasAnc  bool
	fuse    float64
	hasFuse bool
	ref     float64
	hasRef  bool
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
	seq        uint64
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
	e.seq++
	workerHeader := h
	workerHeader.ID = e.seq
	v, _, err := e.w.request(ctx, workerHeader, pcm)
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
	roundScore := func(score float64) float64 {
		if math.IsNaN(score) || math.IsInf(score, 0) {
			return 0
		}
		return math.Round(score*1000) / 1000
	}
	encode := func(event string, id uint64, label string, duration int64, reason string, scores diagnosticScores) error {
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
				fields["score"] = roundScore(scores.best)
				if scores.hasAnc {
					fields["anc_score"] = roundScore(scores.anc)
				}
				if scores.hasFuse {
					fields["fuse_score"] = roundScore(scores.fuse)
				}
				if scores.hasRef {
					fields["ref_score"] = roundScore(scores.ref)
				}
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
	var refTemplate []float64
	if opt.refWAV != "" {
		if !opt.realtime {
			return errProtocol
		}
		var err error
		refTemplate, err = loadRefTemplate(ctx, opt.refWAV, sha, opt.extract)
		if err != nil {
			return err
		}
		defer clear(refTemplate)
	}
	if err := encode("ready", 0, "", 0, "", diagnosticScores{}); err != nil {
		return err
	}
	var tracker *speaker.Tracker
	var seedSum []float64
	var seedCount int
	defer func() {
		clear(seedSum)
		if tracker != nil {
			tracker.Close()
		}
		_ = encode("closed", 0, "", 0, "", diagnosticScores{})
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
		label, reason, scores := "uncertain", "match_uncertain", diagnosticScores{}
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
				vec, vecOK := normalizeFloat32(v)
				clear(v)
				if err != nil {
					clear(vec)
					return errProtocol
				}
				scores.best = result.BestScore
				if result.HasAnchorScore {
					scores.anc = result.AnchorScore
					scores.hasAnc = true
				}
				if opt.realtime && vecOK {
					if seedCount > 0 && len(seedSum) == len(vec) {
						if fused, ok := normalizeFloat64(seedSum); ok {
							scores.fuse = cosineFloat64(vec, fused)
							scores.hasFuse = true
							clear(fused)
						}
					}
					if len(refTemplate) == len(vec) {
						scores.ref = cosineFloat64(vec, refTemplate)
						scores.hasRef = true
					}
					if seedCount == 0 {
						seedSum = append([]float64(nil), vec...)
						seedCount = 1
					} else if seedCount < 3 && h.End-h.Start >= minQualitySamples && len(seedSum) == len(vec) {
						for i := range vec {
							seedSum[i] += vec[i]
						}
						seedCount++
					}
				}
				clear(vec)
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
		if err := encode("observation", h.ID, label, int64((h.End-h.Start)*1000/sampleRate), reason, scores); err != nil {
			return err
		}
	}
	return nil
}

func loadRefTemplate(ctx context.Context, path, sha string, extract func(context.Context, requestHeader, []byte) ([]float32, error)) ([]float64, error) {
	if !filepath.IsAbs(path) || !noSymlinks(path) {
		return nil, errProtocol
	}
	raw, err := boundedFile(path, maxRefWAVBytes)
	if err != nil {
		return nil, errProtocol
	}
	pcm, err := readBoundedWAV(bytes.NewReader(raw), maxRefPCMBytes)
	clear(raw)
	if err != nil {
		return nil, errProtocol
	}
	defer clear(pcm)
	var sum []float64
	chunks := 0
	for offset := 0; offset < len(pcm); offset += refChunkBytes {
		end := offset + refChunkBytes
		if end > len(pcm) {
			end = len(pcm)
		}
		chunk := pcm[offset:end]
		if len(chunk)/2 < minQualitySamples {
			break
		}
		if qualityReasonAt(chunk, minQualitySamples) != "qualified" {
			continue
		}
		startSample := uint64(offset / 2)
		endSample := uint64(end / 2)
		header := requestHeader{
			Version:    protocolVersion,
			ID:         uint64(chunks + 1),
			Session:    "ref_wav",
			Scope:      "realtime-test",
			Generation: 1,
			Start:      startSample,
			End:        endSample,
			ModelSHA:   sha,
			SampleRate: sampleRate,
			PCMBytes:   len(chunk),
		}
		v, err := extract(ctx, header, chunk)
		if err != nil {
			clear(v)
			clear(sum)
			return nil, err
		}
		if !validVector(v, len(v)) {
			clear(v)
			clear(sum)
			return nil, errProtocol
		}
		unit, ok := normalizeFloat32(v)
		clear(v)
		if !ok {
			clear(sum)
			return nil, errProtocol
		}
		if sum == nil {
			sum = unit
		} else {
			if len(unit) != len(sum) {
				clear(unit)
				clear(sum)
				return nil, errProtocol
			}
			for i := range unit {
				sum[i] += unit[i]
			}
			clear(unit)
		}
		chunks++
	}
	if chunks == 0 {
		clear(sum)
		return nil, errProtocol
	}
	template, ok := normalizeFloat64(sum)
	clear(sum)
	if !ok {
		return nil, errProtocol
	}
	return template, nil
}

func normalizeFloat32(input []float32) ([]float64, bool) {
	if len(input) == 0 {
		return nil, false
	}
	vec := make([]float64, len(input))
	var sq float64
	for i, val := range input {
		f := float64(val)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			clear(vec)
			return nil, false
		}
		vec[i] = f
		sq += f * f
	}
	if sq == 0 || math.IsNaN(sq) || math.IsInf(sq, 0) {
		clear(vec)
		return nil, false
	}
	norm := math.Sqrt(sq)
	for i := range vec {
		vec[i] /= norm
	}
	return vec, true
}

func normalizeFloat64(input []float64) ([]float64, bool) {
	if len(input) == 0 {
		return nil, false
	}
	vec := make([]float64, len(input))
	var sq float64
	for i, f := range input {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			clear(vec)
			return nil, false
		}
		vec[i] = f
		sq += f * f
	}
	if sq == 0 || math.IsNaN(sq) || math.IsInf(sq, 0) {
		clear(vec)
		return nil, false
	}
	norm := math.Sqrt(sq)
	for i := range vec {
		vec[i] /= norm
	}
	return vec, true
}

func cosineFloat64(a, b []float64) float64 {
	var dot float64
	for i := range a {
		dot += a[i] * b[i]
	}
	return math.Max(-1, math.Min(1, dot))
}
