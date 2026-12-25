package realtimelive

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"familyrobot/internal/realtimestate"
	"familyrobot/internal/speakerlive"
)

func TestStoryLongPlaybackCleared(t *testing.T) {
	s := memorySession(t, memoryServer(t, t.TempDir()), memoryDeviceA)
	rememberedTurn(s, "讲故事", "旧开头"+strings.Repeat("雨", 600)+"旧末段", true)
	clear := s.addTurn()
	raw, err := s.settle(clear.ctx, clear)
	if err != nil || !strings.Contains(raw, "旧末段") {
		t.Fatalf("missing story ending before clear, err=%v", err)
	}
	if err := s.clearMemory(clear); err != nil {
		t.Fatal(err)
	}
	clean := s.currentMemoryContext(raw)
	if strings.Contains(clean, "旧末段") || strings.Contains(clean, "旧开头") {
		t.Error("story excerpt survived memory clear")
	}
}

// Exercise the real listener, interruption, playback and reply prompt paths.
// The ASR words, audio, device receipts and provider responses are synthetic.
func TestStoryInterruptionResume(t *testing.T) {
	const opening = "小熊推开了门。"
	const unplayed = "窗台上藏着银哨子。"
	const question = "等一下，为什么天会黑"
	const answer = "因为地球在自转。"
	for _, client := range []string{"mac_native", tabletClient} {
		for _, scene := range []string{"partial", "unknown", "background", "echo", "long", "extended"} {
			t.Run(client+"/"+scene, func(t *testing.T) {
				server := memoryServer(t, t.TempDir())
				basis := "CoreAudio_dataPlayedBack"
				prompts := make(chan string, 4)
				r := newAdmissionRig(t, func(s *Session) {
					s.rec.owner = Ownership{DeviceID: memoryDeviceA, ClientType: client, SessionID: strings.Repeat("a", 32)}
					s.ownerErr = nil
					s.wire = &macWire{ws: s.ws}
					if client == tabletClient {
						s.wire = &tabletWire{ws: s.ws}
						basis = realtimestate.WeChatPlayback
					}
					if scene == "background" {
						s.cfg.Speaker = &speakerlive.Config{}
						s.ring = realtimestate.NewAudioRing(64000)
						pcm := append(makeAmplitudePCM(16000, 20), makeAmplitudePCM(48000, 9000)...)
						if err := s.ring.Append(pcm); err != nil {
							t.Fatal(err)
						}
					}
					s.providerEnd = 64000
					server.attachMemory(s)
					if err := s.loadMemory(); err != nil {
						t.Fatal(err)
					}
					s.generate = func(ctx context.Context, id int64, prompt string, pcm []byte, emit func(string, []byte) error) error {
						prompts <- prompt
						if err := emit("text", []byte(answer)); err != nil {
							return err
						}
						return emit("audio", make([]byte, 2880*4))
					}
				})
				receipt := func(id, samples int64, terminal string) {
					t.Helper()
					if err := r.s.receiveReceipt(map[string]any{"id": id, "basis": basis, "completed": samples, "accepted": samples, "terminal": terminal}); err != nil {
						t.Fatal(terminal, err)
					}
				}
				ask := func(item, text string, start int) {
					r.event(t, "input_audio_buffer.speech_started", item, map[string]any{"audio_start_ms": start})
					r.event(t, "input_audio_buffer.speech_stopped", item, map[string]any{"audio_end_ms": start + 900})
					r.final(t, item, text)
					r.sync(t)
				}
				// Only the spoken part is aligned to confirmed samples.
				// Without words the position must stay unknown despite the draft.
				spoken := opening
				const last = "小熊走到了河对岸。"
				if scene == "extended" {
					spoken += strings.Repeat("森林里飘起了雪花。", 150) + last
				} else if scene == "long" {
					spoken += strings.Repeat("森林里飘起了雪花。", 70) + last
				}
				story := echoOutput(t, r, spoken+unplayed, 4)
				receipt(story.turn.ID, 4*1440, "progress")
				for range 4 {
					if ok, err := r.s.binary(story, make([]byte, 2880)); err != nil || !ok {
						t.Fatal("story packet not released", err)
					}
				}
				r.s.mu.Lock()
				story.turn.User = "讲个小熊故事"
				if scene != "unknown" {
					story.turn.Tracker.Add(map[string]any{"sentence_id": 1, "sentence_end": true, "words": []any{map[string]any{"text": spoken, "begin_time": 0, "end_time": 200}}}, 300)
				}
				r.s.mu.Unlock()
				receipt(story.turn.ID, 6*1440, "progress")
				if scene == "echo" {
					ask("echo", "小熊推开", 0)
					assertEchoOutputAlive(t, r, story)
				}
				if scene == "background" {
					ask("tv", "电视里说打折了", 0)
					assertEchoOutputAlive(t, r, story)
				}
				ask("why", question, 1100)
				r.s.mu.Lock()
				cut := story.turn.Cut && story.turn.DrainTarget != nil
				r.s.mu.Unlock()
				if !cut {
					t.Fatal("child did not interrupt story")
				}
				receipt(story.turn.ID, 8*1440, "drained")
				for {
					select {
					case event := <-r.events:
						if event["type"] != "end" {
							continue
						}
						r.s.mu.Lock()
						turn := r.s.output
						if turn == nil || !turn.turn.Ended || turn.turn.User != question || event["id"] != float64(turn.turn.ID) {
							r.s.mu.Unlock()
							t.Fatal("answer belongs to a different turn")
						}
						id, samples := turn.turn.ID, turn.turn.Sent
						r.s.mu.Unlock()
						receipt(id, samples, "played")
					case <-time.After(3 * time.Second):
						t.Fatal("no completed answer")
					}
					break
				}
				ask("resume", "继续刚才的故事", 2200)
				for _, step := range []string{"interruption", "resume"} {
					select {
					case prompt := <-prompts:
						if strings.Contains(prompt, unplayed) || strings.Contains(prompt, "电视里说打折了") || strings.Contains(prompt, opening) != (scene != "unknown") {
							t.Errorf("wrong played story at %s", step)
						}
						if (scene == "long" || scene == "extended") && !strings.Contains(prompt, last) {
							t.Errorf("lost the end of the played story at %s", step)
						}
						if step == "resume" && (!strings.Contains(prompt, question) || !strings.Contains(prompt, answer)) {
							t.Error("lost played side question")
						}
					case <-time.After(3 * time.Second):
						t.Fatal("missing prompt", step)
					}
				}
				r.s.mu.Lock()
				ok := len(r.s.history) == 3 && r.s.history[2].turn.User == "继续刚才的故事"
				r.s.mu.Unlock()
				if !ok {
					t.Fatal("unexpected turn admitted during story")
				}
				if err := r.s.checkpointMemory(); err != nil {
					t.Fatal(err)
				}
				got := memoryContext(t, memorySession(t, server, memoryDeviceA))
				if (scene == "long" || scene == "extended") && !strings.Contains(got, last) {
					t.Error("lost last played words after reconnect")
				}
				if strings.Contains(got, unplayed) || strings.Contains(got, "电视里说打折了") || strings.Contains(got, opening) != (scene != "unknown") || !strings.Contains(got, answer) {
					t.Error("incorrect cross-session playback evidence")
				}
			})
		}
	}
}

// Private speech is excluded from conversation history, but not from the
// device's playback queue. Keep this check independent of the ASR wait.
func TestStoryWaitsForPrivateDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewSession(nil, Config{}, t.TempDir(), nil)
		defer s.cancel()
		old := s.addTurn()
		old.homeworkAllowed = func() bool { return true }
		old.turn.Begun, old.turn.Sent = true, 1440
		old.turn.SealForDrain()
		next := s.addTurn()
		done := make(chan error, 1)
		go func() {
			_, err := s.settle(next.ctx, next)
			done <- err
		}()
		synctest.Wait()
		if len(done) != 0 {
			t.Error("ignored outstanding private playback drain")
		}
		s.mu.Lock()
		old.turn.MarkDrainDone()
		s.mu.Unlock()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

// A long homework exchange must not displace the preceding story's delayed
// playback transcript.
func TestStoryAfterPrivateTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const heard, unplayed = "小熊推开了门。", "窗台上藏着银哨子。"
		s := NewSession(nil, Config{}, t.TempDir(), nil)
		defer s.cancel()
		topic := &homeworkTopic{}
		story := rememberedTurn(s, "讲个小熊故事", heard+unplayed, false)
		story.homeworkFor = topic // Ordinary chat with the homework panel open.
		story.turn.Completed = 8 * 1440
		story.turn.SealForDrain()
		story.turn.MarkDrainDone()
		story.asr = &OutputASR{Done: make(chan struct{})}

		for i := range realtimestate.RecentTurnLimit {
			last := rememberedTurn(s, "", "", true)
			last.homeworkAllowed = func() bool { return true }
			if i%2 == 0 {
				last.homeworkFor = topic // Homework and reminder replies share the privacy guard.
			}
		}
		next := s.addTurn()
		done := make(chan string, 1)
		go func() {
			text, err := s.settle(next.ctx, next)
			if err != nil {
				t.Error(err)
			}
			done <- text
		}()
		synctest.Wait()
		if len(done) != 0 {
			t.Error("private replies displaced the story transcript wait")
		}
		s.mu.Lock()
		story.turn.Tracker.Add(map[string]any{"sentence_id": 1, "sentence_end": true, "words": []any{
			map[string]any{"text": heard, "begin_time": 0, "end_time": 200},
		}}, 300)
		s.mu.Unlock()
		close(story.asr.Done)
		text := <-done
		if !strings.Contains(text, heard) || strings.Contains(text, unplayed) {
			t.Error("resume context did not preserve only the confirmed story opening")
		}

		events, err := os.ReadFile(filepath.Join(s.directory, "events.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, line := range strings.Split(strings.TrimSpace(string(events)), "\n") {
			var event struct {
				Event string
				ID    int64
			}
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatal(err)
			}
			if event.Event == "settled_playback" {
				ids = append(ids, event.ID)
			}
		}
		if len(ids) != 1 || ids[0] != story.turn.ID {
			t.Errorf("expected only the ordinary story in playback history, got IDs %v", ids)
		}
	})
}

func TestStoryReconnectedSelection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		size, limit int
		turnsAfter  int
	}{
		{"recentExact", 1024, 1024, 0},
		{"recentOver", 1025, 1024, 0},
		{"olderExact", 180, 180, 8},
		{"olderOver", 181, 180, 8},
		{"olderTwice", 1300, 180, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := memoryServer(t, t.TempDir())
			old := memorySession(t, server, memoryDeviceA)
			const start, end = "小熊推门", "到达河岸"
			middle := tc.size - len([]rune(start+end))
			story := start + strings.Repeat("雪", middle/2) + strings.Repeat("河", middle-middle/2) + end
			rememberedTurn(old, "讲个故事", story, true)
			for range tc.turnsAfter {
				rememberedTurn(old, "没选中的插问", "插问回复", true)
			}
			if err := old.checkpointMemory(); err != nil {
				t.Fatal(err)
			}

			s := memorySession(t, server, memoryDeviceA)
			provider := memorySelectionProvider(t, `{"intent":"continue","indices":[0]}`, "", nil, nil)
			defer provider.Close()
			s.cfg.URL = "ws" + strings.TrimPrefix(provider.URL, "http")
			rt := rememberedTurn(s, "继续上次的故事", "", false)
			raw, err := s.selectMemoryContext(rt, "{}", rt.turn.User)
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Prior struct {
					Selected []memoryTurn `json:"selected_excerpts"`
				} `json:"prior_session_memory"`
			}
			if err := json.Unmarshal([]byte(raw), &result); err != nil || len(result.Prior.Selected) != 1 {
				t.Fatalf("expected just the selected story, err=%v", err)
			}
			got := result.Prior.Selected[0].Assistant
			if len([]rune(got)) != tc.limit || !strings.HasPrefix(got, start) || !strings.HasSuffix(got, end) {
				t.Fatalf("story lost its opening, ending or size after selection (%d runes)", len([]rune(got)))
			}
			if tc.size == tc.limit && got != story {
				t.Error("story changed at the exact limit")
			}
			if tc.size > tc.limit {
				head, tail, ok := strings.Cut(got, "…")
				if !ok || !strings.HasPrefix(story, head) || !strings.HasSuffix(story, tail) ||
					min(len([]rune(head)), len([]rune(tail))) < tc.limit/2-1 {
					t.Error("expected balanced excerpts of the played story separated by one omission marker")
				}
			}
		})
	}
}
