package session

import (
	"slices"
	"testing"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/vad"
)

func TestAppendCaptureTail(t *testing.T) {
	tail := make([]float32, 511)
	tail[0], tail[510] = 0.25, 0.75
	o := NewOrchestrator(Config{SampleRate: 16000}, Dependencies{})
	o.speechBuffer = []float32{0.5}
	o.appendCaptureTailLocked(tail)
	if !slices.Equal(o.speechBuffer, append([]float32{0.5}, tail...)) || len(o.sessionAudioBuffer) != 0 {
		t.Fatal("partial frame must extend outstanding speech exactly once")
	}

	o.speechBuffer = nil
	o.appendCaptureTailLocked(tail)
	if !slices.Equal(o.sessionAudioBuffer, tail) {
		t.Fatal("partial frame was lost from the no-speech fallback")
	}

	o.sessionAudioBuffer = nil
	o.submittedAudio = true
	o.appendCaptureTailLocked(tail)
	if len(o.speechBuffer) != 0 || len(o.sessionAudioBuffer) != 0 {
		t.Fatal("idle partial frame after a completed utterance created a new job")
	}
	backlog := make([]float32, 4001)
	backlog[0], backlog[4000] = 0.5, 0.25
	o.appendCaptureTailLocked(backlog)
	if !slices.Equal(o.speechBuffer, backlog) {
		t.Fatal("unread backlog after a completed utterance was lost")
	}
	o.speechBuffer = nil
	o.isSpeaking = true
	o.appendCaptureTailLocked(tail)
	if !slices.Equal(o.speechBuffer, tail) {
		t.Fatal("active speech split by the window limit lost its final frame")
	}
}

func TestStopWhileSpeechStartIsPending(t *testing.T) {
	for _, tc := range []struct {
		name    string
		frames  int
		prior   bool
		cancel  bool
		wantNew bool
	}{
		{"short final utterance", 8, false, false, true},
		{"below fallback minimum", 7, false, false, false},
		{"resuming before prior flush", 8, true, false, true},
		{"cancelled by silence", 8, false, true, false},
		{"idle pre-roll", 0, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := vad.DefaultGateConfig()
			cfg.MinSpeechDuration = time.Hour // Keep the gate pending without sleeping.
			gate := vad.NewGate(cfg)
			o := NewOrchestrator(Config{SampleRate: 16000}, Dependencies{Gate: gate})
			o.submittedAudio = true
			var want []float32
			if tc.prior {
				o.speechBuffer = []float32{0.125}
				want = append(want, 0.125)
			}
			for i := 0; i < 8; i++ {
				gate.Process(0)
				o.preRollBuffer = append(o.preRollBuffer, make([]float32, 512))
			}
			for i := 0; i < tc.frames; i++ {
				gate.Process(0.9)
				frame := make([]float32, 512)
				frame[0] = float32(i+1) / 10
				o.preRollBuffer = append(o.preRollBuffer, frame)
				if tc.wantNew {
					want = append(want, frame...)
				}
			}
			if tc.cancel {
				gate.Process(0)
				o.preRollBuffer = append(o.preRollBuffer[1:], make([]float32, 512))
			}
			tail := make([]float32, 200)
			tail[199] = 0.75
			if tc.wantNew {
				want = append(want, tail...)
			}
			o.appendCaptureTailLocked(tail)
			if !slices.Equal(o.speechBuffer, want) {
				t.Fatalf("stop produced %d samples, want %d in capture order", len(o.speechBuffer), len(want))
			}
		})
	}
}
