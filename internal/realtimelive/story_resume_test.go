package realtimelive

import (
	"context"
	"strings"
	"testing"
	"time"

	"familyrobot/internal/realtimestate"
	"familyrobot/internal/speakerlive"
)

// Exercise the real listener, interruption, playback and reply prompt paths.
// The ASR words, audio, device receipts and provider responses are synthetic.
func TestStoryInterruptionResume(t *testing.T) {
	const opening = "小熊推开了门。"
	const unplayed = "窗台上藏着银哨子。"
	const question = "等一下，为什么天会黑"
	const answer = "因为地球在自转。"
	for _, client := range []string{"mac_native", tabletClient} {
		for _, scene := range []string{"partial", "unknown", "background", "echo"} {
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
				// Only the opening is aligned to confirmed samples. Without words
				// even that opening must stay unknown, despite the draft.
				story := echoOutput(t, r, opening+unplayed, 4)
				receipt(story.turn.ID, 4*1440, "progress")
				for range 4 {
					if ok, err := r.s.binary(story, make([]byte, 2880)); err != nil || !ok {
						t.Fatal("story packet not released", err)
					}
				}
				r.s.mu.Lock()
				story.turn.User = "讲个小熊故事"
				if scene != "unknown" {
					story.turn.Tracker.Add(map[string]any{"sentence_id": 1, "sentence_end": true, "words": []any{map[string]any{"text": opening, "begin_time": 0, "end_time": 200}}}, 300)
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
				if strings.Contains(got, unplayed) || strings.Contains(got, "电视里说打折了") || strings.Contains(got, opening) != (scene != "unknown") || !strings.Contains(got, answer) {
					t.Error("incorrect cross-session playback evidence")
				}
			})
		}
	}
}
