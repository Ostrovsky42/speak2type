package session

import (
	"testing"

	"github.com/Ostrovsky42/speak2type/internal/asr"
	"github.com/Ostrovsky42/speak2type/internal/audio"
	"github.com/Ostrovsky42/speak2type/internal/event"
	"github.com/Ostrovsky42/speak2type/internal/merger"
)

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
				if len(o.outstanding) != 1 {
					t.Fatal("expected one VAD submission")
				}
				o.acceptResultLocked(asr.TranscriptionChunk{WindowID: 1}) // Before Stop.
				o.appendSessionAudioLocked(samples)
			}
			if tc.tail {
				o.speechBuffer = samples
			}

			o.StopSession()
			if len(o.outstanding) != tc.wantPending {
				t.Fatalf("pending after stop = %d, want %d", len(o.outstanding), tc.wantPending)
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
	if len(o.outstanding) != 3 {
		t.Fatalf("pending = %d, want 3 surviving jobs", len(o.outstanding))
	}
	for _, id := range []uint64{4, 5, 6} {
		o.acceptResultLocked(asr.TranscriptionChunk{WindowID: id})
	}
	o.StopSession()
	unsubscribe()
	failures := 0
	seen := make(map[uint64]string)
	for e := range events {
		switch e.Type {
		case event.TypeWindowFinished:
			if _, ok := seen[e.WindowID]; ok {
				t.Fatalf("repeated outcome %d", e.WindowID)
			}
			seen[e.WindowID] = e.Outcome
		case event.TypeError:
			failures++
			if e.ErrorCode != "asr_overflow" {
				t.Fatalf("unexpected error code %q", e.ErrorCode)
			}
		case event.TypeDone:
			t.Fatal("partial session reported success")
		}
	}
	for id := uint64(1); id <= 6; id++ {
		want := "silence"
		if id <= 3 {
			want = "asr_overflow"
		}
		if seen[id] != want {
			t.Fatalf("window %d outcome %q, want %q", id, seen[id], want)
		}
	}
	if failures != 1 || o.state != StateIdle || bus.Snapshot().State != event.StateError {
		t.Fatalf("errors=%d state=%s outcome=%s", failures, o.state, bus.Snapshot().State)
	}
}
