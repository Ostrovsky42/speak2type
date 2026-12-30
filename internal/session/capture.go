package session

import (
	"slices"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/asr"
)

func (o *Orchestrator) resetCaptureLocked() {
	o.deps.Gate.Reset()
	o.speechBuffer = nil
	o.sessionAudioBuffer = nil
	o.preRollBuffer = nil
	o.isSpeaking = false
	o.submittedAudio = false
	o.fallbackTruncated = false

	// Retain at least the time it takes to confirm the onset, plus enough
	// context for leading consonants under the default 300 ms threshold.
	duration := max(500*time.Millisecond, o.profile.VAD.MinSpeechDuration)
	samples := int(duration * time.Duration(o.conf.SampleRate) / time.Second)
	o.preRollLimit = (samples + o.conf.ChunkSize - 1) / o.conf.ChunkSize
}

// Once the device has stopped its bounded tail is immutable. Pace submission
// by completions from both downstream queues. Reserve enough room for the
// current frame to end a phrase and for every in-flight job to produce text.
// No goroutine blocks waiting for capacity while holding the session lock.
func (o *Orchestrator) drainLocked() {
	for len(o.outstanding) < asr.QueueCapacity && o.pendingInput+len(o.outstanding) < maxPendingInput {
		if len(o.tail) < o.conf.ChunkSize {
			o.appendCaptureTailLocked(o.tail)
			o.tail = nil
			o.draining = false
			o.flushAudioLocked()
			if !o.submittedAudio {
				o.flushSessionAudioFallbackLocked()
			}
			return
		}
		o.processFrameLocked(o.tail[:o.conf.ChunkSize])
		o.tail = o.tail[o.conf.ChunkSize:]
	}
}

// The same code handles live capture, catching up after a stall and the tail
// drained at Stop. All thresholds depend on audio time, never on poll timing.
func (o *Orchestrator) processFrameLocked(chunk []float32) {
	prob, err := o.deps.VAD.Process(chunk)
	if err != nil {
		o.failLocked("vad_error", err.Error(), "check the VAD model and audio format")
		return
	}
	_, active := o.deps.Gate.ProcessFrame(prob, len(chunk), o.conf.SampleRate)
	o.appendSessionAudioLocked(chunk)

	if active {
		if !o.isSpeaking {
			o.isSpeaking = true
			for _, frame := range o.preRollBuffer {
				o.speechBuffer = append(o.speechBuffer, frame...)
			}
			o.preRollBuffer = nil
		}
		o.speechBuffer = append(o.speechBuffer, chunk...)
		if len(o.speechBuffer) >= o.conf.SampleRate*7 {
			o.flushAudioLocked()
		}
		return
	}

	// The gate already required the configured trailing silence.
	if o.isSpeaking {
		o.isSpeaking = false
		o.flushAudioLocked()
	}
	// Reuse the oldest frame once the bounded pre-roll fills up. The live
	// chunk belongs to the ticker and is overwritten on the next read.
	if len(o.preRollBuffer) < o.preRollLimit {
		o.preRollBuffer = append(o.preRollBuffer, slices.Clone(chunk))
	} else {
		oldest := o.preRollBuffer[0]
		copy(o.preRollBuffer, o.preRollBuffer[1:])
		copy(oldest, chunk)
		o.preRollBuffer[len(o.preRollBuffer)-1] = oldest
	}
}

func (o *Orchestrator) flushAudioLocked() {
	if len(o.speechBuffer) > 0 {
		o.submitAudioLocked(o.speechBuffer, "vad")
		o.speechBuffer = nil
	}
}

func (o *Orchestrator) appendSessionAudioLocked(chunk []float32) {
	if o.submittedAudio {
		return
	}
	o.sessionAudioBuffer = append(o.sessionAudioBuffer, chunk...)
	if overflow := len(o.sessionAudioBuffer) - o.conf.SampleRate*30; overflow > 0 {
		o.sessionAudioBuffer = o.sessionAudioBuffer[overflow:]
		o.fallbackTruncated = true
	}
}

func (o *Orchestrator) flushSessionAudioFallbackLocked() {
	if len(o.sessionAudioBuffer) >= o.conf.SampleRate/4 {
		if o.fallbackTruncated {
			o.failLocked("fallback_truncated", "only the last 30 seconds reached ASR", "check the VAD thresholds")
		}
		o.submitAudioLocked(o.sessionAudioBuffer, "session_fallback")
	}
	o.sessionAudioBuffer = nil
}

// appendCaptureTailLocked routes unread samples from the stopped device once.
func (o *Orchestrator) appendCaptureTailLocked(tail []float32) {
	hasSpeech := o.isSpeaking || len(o.speechBuffer) > 0
	if !hasSpeech && !o.submittedAudio {
		// This fallback already contains every pre-roll frame.
		o.appendSessionAudioLocked(tail)
		return
	}

	// Stop may precede the gate's speech-start confirmation. Only recover the
	// voiced suffix, never the older silence or audio submitted previously.
	var pending [][]float32
	if len(o.preRollBuffer) > 0 {
		n := min(len(o.preRollBuffer), o.deps.Gate.PendingSpeechFrames())
		pending = o.preRollBuffer[len(o.preRollBuffer)-n:]
		o.preRollBuffer = nil
	}
	samples := len(tail)
	for _, frame := range pending {
		samples += len(frame)
	}
	if !hasSpeech && samples < o.conf.SampleRate/4 {
		return
	}
	for _, frame := range pending {
		o.speechBuffer = append(o.speechBuffer, frame...)
	}
	o.speechBuffer = append(o.speechBuffer, tail...)
}
