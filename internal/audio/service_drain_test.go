package audio

import (
	"slices"
	"testing"
)

func TestDrainStoppedCapture(t *testing.T) {
	a := &AudioService{ringBuffer: NewRingBuffer(RingBufferConfig{DurationSeconds: 1, SampleRate: 16000})}
	for _, n := range []int{1, 511, 512, 1025} {
		samples := make([]float32, n)
		for i := range samples {
			samples[i] = float32(i+1) / float32(n)
		}
		a.ringBuffer.Write(samples)
		if got := a.Drain(); !slices.Equal(got, samples) {
			t.Fatalf("drain of %d samples returned %d or changed the samples", n, len(got))
		}
		if got := a.Drain(); len(got) != 0 {
			t.Fatalf("drained %d stale samples a second time", len(got))
		}
	}
}

func TestRecordingReportsEvictedSamples(t *testing.T) {
	a := &AudioService{ringBuffer: NewRingBuffer(RingBufferConfig{DurationSeconds: 1, SampleRate: 4})}
	a.onAudioCallback(make([]byte, 5*4), 5, 4)
	stats := a.GetStats()
	if stats.BufferStats.Available != 3 || stats.DroppedFrames != 2 || stats.DropRate != 40 {
		t.Fatalf("unexpected accounting: %+v", stats)
	}
	a.Drain()
	if a.OverwrittenSamples() != 2 {
		t.Fatal("draining must preserve the number of lost samples")
	}
	a.ringBuffer.Reset()
	if a.OverwrittenSamples() != 0 {
		t.Fatal("a new recording inherited the previous loss")
	}
}
