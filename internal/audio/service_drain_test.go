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
