package vad

import (
	"testing"
	"time"
)

func TestGateCountsSamplesAcrossIrregularFrames(t *testing.T) {
	g := NewGate(DefaultGateConfig())
	// 300 ms = 4,800 samples, 500 ms = 8,000 samples. Both transitions
	// include the current frame, independent of how fast the loop runs.
	for i, tc := range []struct {
		prob    float32
		samples int
		event   GateEvent
		active  bool
		pending int
	}{
		{0.5, 123, EventNone, false, 1},
		{0.5, 4676, EventNone, false, 2},
		{0.5, 1, EventSpeechStart, true, 0},
		{0.2, 7999, EventNone, true, 0},
		{0.35, 1, EventNone, true, 0}, // At the end threshold, silence is interrupted.
		{0.2, 1, EventNone, true, 0},
		{0.2, 7999, EventSpeechEnd, false, 0},
		{0.8, 4799, EventNone, false, 1},
		{0.49, 1, EventNone, false, 0},
		{0.9, 1, EventNone, false, 1},
	} {
		event, active := g.ProcessFrame(tc.prob, tc.samples, 16000)
		if event != tc.event || active != tc.active || g.PendingSpeechFrames() != tc.pending {
			t.Fatalf("frame %d: got (%v, %v, %d), want (%v, %v, %d)", i, event, active, g.PendingSpeechFrames(), tc.event, tc.active, tc.pending)
		}
	}
}

func TestGateDefaultFrame(t *testing.T) {
	g := NewGate(DefaultGateConfig())
	for i := 1; i <= 10; i++ {
		_, active := g.Process(0.8)
		if active != (i == 10) {
			t.Fatalf("speech active = %v after %d frames", active, i)
		}
	}
	for i := 1; i <= 16; i++ {
		_, active := g.Process(0.1)
		if active != (i < 16) {
			t.Fatalf("speech active = %v after %d silence frames", active, i)
		}
	}
}

func TestGateZeroDurationHysteresis(t *testing.T) {
	g := NewGate(GateConfig{ThresholdStart: 0.8, ThresholdEnd: 0.2})
	for _, tc := range []struct {
		prob   float32
		event  GateEvent
		active bool
	}{
		{0.5, EventNone, false},
		{0.8, EventSpeechStart, true},
		{0.5, EventNone, true},
		{0.2, EventNone, true},
		{0.1, EventSpeechEnd, false},
	} {
		if event, active := g.Process(tc.prob); event != tc.event || active != tc.active {
			t.Fatalf("probability %v: got (%v, %v), want (%v, %v)", tc.prob, event, active, tc.event, tc.active)
		}
	}
}

func TestGateRateAndProfileChanges(t *testing.T) {
	cfg := DefaultGateConfig()
	cfg.MinSpeechDuration = time.Millisecond
	g := NewGate(cfg)
	// 1 ms at 44.1 kHz requires 45 whole samples, regardless of partitioning.
	g.ProcessFrame(0.9, 44, 44100)
	if g.PendingSpeechFrames() != 1 {
		t.Fatal("fractional sample threshold was rounded down")
	}
	if event, _ := g.ProcessFrame(0.9, 1, 44100); event != EventSpeechStart {
		t.Fatal("missing start at 45 samples")
	}
	g.ProcessFrame(0.1, 3999, 8000)
	cfg.ThresholdEnd = 0.3
	g.SetConfig(cfg)
	if g.Config() != cfg {
		t.Fatal("gate did not retain the new thresholds")
	}
	if event, active := g.ProcessFrame(0.1, 1, 8000); event != EventNone || !active {
		t.Fatal("changing profile must discard pending silence but preserve active speech")
	}
	g.Reset()
	g.ProcessFrame(0.9, 15, 16000)
	g.ProcessFrame(0.9, 1, 8000)
	if g.CurrentState() != StateSilence || g.PendingSpeechFrames() != 1 {
		t.Fatal("pending samples carried across a rate change")
	}
	cfg.ThresholdStart = 0.7
	g.SetConfig(cfg)
	if g.PendingSpeechFrames() != 0 {
		t.Fatal("pending speech survived the profile change")
	}
	g.ProcessFrame(0.9, 7, 8000)
	g.Reset()
	g.ProcessFrame(0.9, 0, 8000)
	g.ProcessFrame(0.9, 8, 0)
	if g.CurrentState() != StateSilence || g.PendingSpeechFrames() != 0 {
		t.Fatal("reset or invalid frames left a pending transition")
	}
}
