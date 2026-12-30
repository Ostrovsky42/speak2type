//go:build tinyasr && cgo

package e2e

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/asr"
	"github.com/Ostrovsky42/speak2type/internal/audio"
	"github.com/Ostrovsky42/speak2type/internal/event"
	"github.com/Ostrovsky42/speak2type/internal/merger"
	"github.com/Ostrovsky42/speak2type/internal/session"
	"github.com/Ostrovsky42/speak2type/internal/vad"
)

// Present the entire recording at Stop, like a capture backlog. This exercises
// the real frame loop without a physical microphone or real-time sleeps.
type fixtureCapture struct{ pcm []float32 }

func (*fixtureCapture) Start() error               { return nil }
func (*fixtureCapture) Stop() error                { return nil }
func (*fixtureCapture) Available() int             { return 0 }
func (*fixtureCapture) Read([]float32) int         { return 0 }
func (*fixtureCapture) OverwrittenSamples() uint64 { return 0 }
func (c *fixtureCapture) Drain() []float32 {
	pcm := c.pcm
	c.pcm = nil
	return pcm
}

type fixtureEditor struct{ pasted []string }

func (*fixtureEditor) CaptureTargetWindow() string { return "editor" }
func (*fixtureEditor) FocusTargetWindow() error    { return nil }
func (*fixtureEditor) IsTargetWindowActive() bool  { return true }
func (e *fixtureEditor) PasteContext(_ context.Context, text string, _ bool) error {
	e.pasted = append(e.pasted, text)
	return nil
}

// Measure what actually reaches the native decoder. Recognizing the complete
// fallback recording would otherwise mask a broken gate or stop-time drain.
type observedASR struct {
	*asr.ASRService
	submitted int
}

func (s *observedASR) SubmitTracked(w asr.AudioWindow) (*asr.AudioWindow, error) {
	s.submitted += len(w.Samples)
	return s.ASRService.SubmitTracked(w)
}

func TestTinyASRSpeechPipeline(t *testing.T) {
	dir := os.Getenv("SPEAK2TYPE_TEST_SPEECH")
	if dir == "" {
		t.Skip("requires the pinned speech fixtures")
	}
	t.Chdir(findProjectRoot())
	cfg := vad.DefaultConfig()
	detector, err := vad.NewVADService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer detector.Close()
	recognizer, err := asr.NewASRService(asr.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	recognizer.Start()
	defer recognizer.Stop()

	for _, tc := range []struct{ file, lang, keyword string }{
		{"ru.wav", "ru", "месте"},
		{"uk.wav", "uk", "воду"},
		{"jfk.wav", "en", "fellow"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			if err := recognizer.SetLanguageMode(tc.lang); err != nil {
				t.Fatal(err)
			}
			speech, err := audio.ReadWavFile(filepath.Join(dir, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			// Leave more silence on both sides than the gate can retain.
			pcm := make([]float32, cfg.SampleRate+len(speech)+2*cfg.SampleRate)
			copy(pcm[cfg.SampleRate:], speech)
			decoder := &observedASR{ASRService: recognizer}
			editor := &fixtureEditor{}
			bus := event.NewBus()
			o := session.NewOrchestrator(session.Config{
				SampleRate: cfg.SampleRate,
				ChunkSize:  cfg.ChunkSize,
			}, session.Dependencies{
				Audio:  &fixtureCapture{pcm: pcm},
				VAD:    detector,
				Gate:   vad.NewGate(vad.DefaultGateConfig()),
				ASR:    decoder,
				Merger: merger.NewMergerService(merger.DefaultConfig()),
				Input:  editor,
			})
			o.SetEventBus(bus)
			o.Start()
			defer o.Stop()
			if err := o.StartSession(session.ModeContinuous); err != nil {
				t.Fatal(err)
			}
			o.StopSession()

			timeout := time.After(45 * time.Second)
			for {
				select {
				case evt := <-o.Events():
					if evt.Type == session.EventError {
						t.Fatalf("pipeline error: %v", evt.Error)
					}
					if evt.Type != session.EventStateChange || evt.State != session.StateIdle {
						continue
					}
					state := o.GetIPCState()
					if state.State != "idle" || state.PendingASR != 0 || state.PendingInput != 0 ||
						state.LastError != "" || state.FailedWindows != 0 || state.WindowCount == 0 ||
						state.FinishedWindows != state.WindowCount {
						t.Fatalf("unfinished session: %+v", state)
					}
					if got := bus.Snapshot().State; got != event.StateDone {
						t.Fatalf("outcome = %s, want done", got)
					}
					if decoder.submitted == 0 || decoder.submitted >= len(pcm) {
						t.Fatalf("expected VAD-trimmed speech, submitted %d of %d samples", decoder.submitted, len(pcm))
					}
					text := strings.ToLower(strings.Join(editor.pasted, " "))
					if strings.Count(text, tc.keyword) != 1 {
						t.Fatalf("expected %q once in %q", tc.keyword, text)
					}
					return
				case <-timeout:
					t.Fatal("timeout waiting for the recording to return to idle")
				}
			}
		})
	}
}
