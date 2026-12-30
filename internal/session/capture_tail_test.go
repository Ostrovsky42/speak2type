package session

import (
	"slices"
	"testing"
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
