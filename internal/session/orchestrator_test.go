package session

import (
	"testing"

	"github.com/Ostrovsky42/speak2type/internal/asr"
	"github.com/Ostrovsky42/speak2type/internal/audio"
	"github.com/Ostrovsky42/speak2type/internal/event"
	"github.com/Ostrovsky42/speak2type/internal/input"
	"github.com/Ostrovsky42/speak2type/internal/merger"
)

// TestOrchestrator_StateFlow verifies basic state transitions
func TestOrchestrator_StateFlow(t *testing.T) {
	// Note: We can't easily init full Audio/VAD in unit test without libs.
	// We'll test the logic via mock dependencies if possible, or just focus on state.

	deps := Dependencies{
		// Leaving nil for now as NewOrchestrator doesn't start them immediately
		// but StartSession does. Proper mocking would be better.
	}

	orch := NewOrchestrator(Config{SampleRate: 16000, ChunkSize: 512}, deps)

	if orch.state != StateIdle {
		t.Errorf("Expected StateIdle, got %s", orch.state)
	}
}

func TestStopSessionFallback(t *testing.T) {
	for _, tc := range []struct {
		name        string
		drained     bool
		tail        bool
		wantPending int
	}{
		{"no VAD window uses fallback", false, false, 1},
		{"drained VAD window is not replayed", true, false, 0},
		{"speech after drained window still flushes", true, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Use only the queue. Never start a worker or open the microphone.
			svc, err := asr.NewASRService(asr.ASRConfig{Provider: asr.ProviderOpenAI, APIKey: "unused"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(svc.Stop)
			o := NewOrchestrator(Config{SampleRate: 16000}, Dependencies{
				Audio:  &audio.AudioService{},
				ASR:    svc,
				Merger: merger.NewMergerService(merger.DefaultConfig()),
			})
			o.state = StateListening
			samples := make([]float32, 8000)
			o.appendSessionAudioLocked(samples)
			if tc.drained {
				o.speechBuffer = samples
				o.flushAudioLocked()
				if o.pendingASR != 1 {
					t.Fatal("expected one VAD submission")
				}
				o.pendingASR = 0 // Its result arrived before the stop hotkey.
				o.appendSessionAudioLocked(samples)
			}
			if tc.tail {
				o.speechBuffer = samples
			}

			o.StopSession()
			if o.pendingASR != tc.wantPending {
				t.Fatalf("pending after stop = %d, want %d", o.pendingASR, tc.wantPending)
			}
			if tc.wantPending == 0 && o.state != StateIdle {
				t.Fatalf("drained session did not finish: %s", o.state)
			}
		})
	}
}

// TestMergerIntegration simulates ASR results feeding into the pipeline
func TestMergerIntegration(t *testing.T) {
	m := merger.NewMergerService(merger.DefaultConfig())

	// Step 1: Initial speech
	c, tent := m.Process("Привет")
	if c != "" || tent != "Привет" {
		t.Errorf("Step 1 failed: c='%s', tent='%s'", c, tent)
	}

	// Step 2: More text
	c, tent = m.Process("Привет мир как")
	// Merger might still keep it tentative if they are all new
	t.Logf("Step 2: c='%s', tent='%s'", c, tent)

	// Step 3: Significantly more text to force commitment
	c, tent = m.Process("Привет мир как дела сегодня в")
	t.Logf("Step 3: c='%s', tent='%s'", c, tent)
	if c == "" && tent == "" {
		t.Errorf("Merger returned empty strings")
	}
}

func TestTranscriptionInjectionFlow(t *testing.T) {
	dryRun, err := input.NewKeyboardInjector(input.Config{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		live  *input.KeyboardInjector
		final *input.KeyboardInjector
		want  event.State
	}{
		{"both succeed", dryRun, dryRun, event.StateDone},
		{"failed while listening", nil, dryRun, event.StateError},
		{"failed final injection", dryRun, nil, event.StateError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := event.NewBus()
			o := NewOrchestrator(Config{}, Dependencies{
				Audio:  &audio.AudioService{},
				Merger: merger.NewMergerService(merger.DefaultConfig()),
				Input:  tc.live,
			})
			o.SetEventBus(bus)
			o.state = StateListening
			o.deps.Merger.ProcessFinalWindow("Первая.")
			committed, _ := o.deps.Merger.ProcessFinalWindow("Вторая.")
			o.injectText(committed)
			o.deps.Input = tc.final
			o.StopSession()
			if o.state != StateIdle || bus.Snapshot().State != tc.want {
				t.Fatalf("state %s, outcome %s, want idle and %s", o.state, bus.Snapshot().State, tc.want)
			}
		})
	}
}

func TestASROverloadReportsOneFailureAndReturnsIdle(t *testing.T) {
	// No worker: the fourth submission must displace a real queued window.
	svc, err := asr.NewASRService(asr.ASRConfig{Provider: asr.ProviderOpenAI, APIKey: "unused"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Stop)
	bus := event.NewBus()
	events, unsubscribe := bus.Subscribe("test", 32)
	o := NewOrchestrator(Config{}, Dependencies{
		Audio:  &audio.AudioService{},
		Merger: merger.NewMergerService(merger.DefaultConfig()),
		ASR:    svc,
	})
	o.SetEventBus(bus)
	o.state = StateListening
	for i := 0; i < 6; i++ {
		o.submitAudioLocked([]float32{0.25}, "test")
	}
	if o.pendingASR != 3 {
		t.Fatalf("pending = %d, want 3 surviving jobs", o.pendingASR)
	}
	o.pendingASR = 0 // Simulate successful completion of the surviving jobs.
	o.StopSession()
	unsubscribe()
	failures := 0
	for e := range events {
		switch e.Type {
		case event.TypeError:
			failures++
			if e.ErrorCode != "asr_overflow" {
				t.Fatalf("unexpected error code %q", e.ErrorCode)
			}
		case event.TypeDone:
			t.Fatal("partial session reported success")
		}
	}
	if failures != 1 || o.state != StateIdle || bus.Snapshot().State != event.StateError {
		t.Fatalf("errors=%d state=%s outcome=%s", failures, o.state, bus.Snapshot().State)
	}
}
