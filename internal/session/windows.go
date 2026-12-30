package session

import (
	"errors"
	"fmt"
	"slices"

	"github.com/Ostrovsky42/speak2type/internal/asr"
	"github.com/Ostrovsky42/speak2type/internal/event"
)

// All methods here run with o.mu held. Each numbered window is either in
// outstanding, counted by pendingInput, or has exactly one terminal outcome.
func (o *Orchestrator) submitAudioLocked(samples []float32, source string) {
	o.windowCount++
	window := asr.AudioWindow{
		SessionID: o.sessionID,
		WindowID:  o.windowCount,
		Samples:   slices.Clone(samples),
	}
	// Fallback only applies when the detector never submitted a window.
	// A rejection must not replay older speech.
	o.submittedAudio = true
	o.sessionAudioBuffer = nil
	evicted, err := o.deps.ASR.SubmitTracked(window)
	if evicted != nil && evicted.SessionID == o.sessionID {
		if index := slices.Index(o.outstanding, evicted.WindowID); index >= 0 {
			o.outstanding = slices.Delete(o.outstanding, index, index+1)
			o.windowFinishedLocked(evicted.WindowID, "asr_overflow", true)
			o.failLocked("asr_overflow", "ASR queue full, speech was dropped", "repeat the missing speech")
		}
	}
	if err != nil {
		o.windowFinishedLocked(window.WindowID, "asr_submit_failed", true)
		o.failLocked("asr_submit_failed", fmt.Sprintf("%s: %v", source, err), "check model files")
		return
	}
	o.outstanding = append(o.outstanding, window.WindowID)
}

func (o *Orchestrator) acceptResultLocked(res asr.TranscriptionChunk) {
	if o.state == StateIdle || o.closed || res.SessionID != o.sessionID {
		return
	}
	index := slices.Index(o.outstanding, res.WindowID)
	if index < 0 {
		return // Already completed or evicted. Never count a result twice.
	}
	o.outstanding = slices.Delete(o.outstanding, index, index+1)
	switch {
	case index != 0:
		// A single worker guarantees FIFO. Fail closed on a broken provider
		// instead of reordering two phrases in the target editor.
		o.windowFinishedLocked(res.WindowID, "asr_order", true)
		o.failLocked("asr_order", "ASR returned windows out of order", "restart the daemon")
	case res.Error != nil:
		o.windowFinishedLocked(res.WindowID, "asr_error", true)
		o.failLocked("asr_error", res.Error.Error(), "check the speech model")
	default:
		text := o.deps.Merger.ProcessFinalWindow(res.Text)
		if text == "" {
			o.windowFinishedLocked(res.WindowID, "silence", false)
		} else {
			o.committedLen += len(text)
			o.emitLocked(Event{Type: EventFullText, WindowID: res.WindowID, Text: text, Committed: text})
			o.queuePasteLocked(pasteJob{sessionID: res.SessionID, windowID: res.WindowID, text: text})
		}
	}
	o.finishLocked()
}

func (o *Orchestrator) windowFinishedLocked(id uint64, outcome string, failed bool) {
	o.finishedWindows++
	if failed {
		o.failedWindows++
	}
	o.publishLocked(event.Event{Type: event.TypeWindowFinished, WindowID: id, Outcome: outcome})
}

func (o *Orchestrator) abortLocked(code, message string) {
	if o.state == StateListening {
		_ = o.deps.Audio.Stop()
		o.setStateLocked(StateProcessing)
	}
	o.tail = nil
	o.draining = false
	o.failLocked(code, message, "start a new recording after restarting the daemon")
	for _, id := range o.outstanding {
		o.windowFinishedLocked(id, "cancelled", true)
	}
	o.outstanding = nil
	o.finishLocked()
}

// A failure is latched even if later windows succeed. Idle means the next
// recording may begin, and is independent of this recording's outcome.
func (o *Orchestrator) failLocked(code, message, hint string) {
	if o.lastError != "" {
		return
	}
	o.lastError = code
	o.emitLocked(Event{Type: EventError, Error: errors.New(message)})
	o.publishLocked(event.Event{
		Type:      event.TypeError,
		Level:     event.LevelError,
		State:     event.StateError,
		ErrorCode: code,
		Message:   message,
		Hint:      hint,
	})
}

func (o *Orchestrator) finishLocked() {
	if o.state != StateProcessing {
		return
	}
	if o.draining {
		o.drainLocked()
	}
	if o.draining || len(o.outstanding) != 0 {
		return
	}
	if !o.transcriptionFinished {
		o.transcriptionFinished = true
		state := event.StateTranscribing
		if o.pendingInput > 0 {
			state = event.StateInjecting
		}
		o.publishLocked(event.Event{
			Type:    event.TypeTranscriptionFinished,
			State:   state,
			TextLen: o.committedLen,
		})
	}
	if o.pendingInput != 0 {
		return
	}
	if o.finishedWindows != o.windowCount {
		o.failLocked("window_accounting", "missing speech window outcome", "check the dictation result")
	}
	if o.lastError == "" {
		o.publishLocked(event.Event{Type: event.TypeDone, State: event.StateDone})
	} else {
		o.publishLocked(event.Event{
			Type:      event.TypeSessionFailed,
			State:     event.StateError,
			Level:     event.LevelError,
			ErrorCode: o.lastError,
		})
	}
	o.setStateLocked(StateIdle)
}

func (o *Orchestrator) setStateLocked(s State) {
	o.state = s
	o.emitLocked(Event{Type: EventStateChange})
	o.broadcastLocked()
}

func (o *Orchestrator) publishLocked(evt event.Event) {
	if o.bus == nil {
		return
	}
	evt.SessionID = o.sessionID
	if evt.Level == "" {
		evt.Level = event.LevelInfo
	}
	if o.lastError != "" && evt.State != "" {
		evt.State = event.StateError
	}
	o.bus.Publish(evt)
}

// Console updates are best effort. An absent reader must never stall audio
// or prevent shutdown. IPC counters and the event bus are independent.
func (o *Orchestrator) emitLocked(evt Event) {
	evt.SessionID, evt.State = o.sessionID, o.state
	select {
	case o.events <- evt:
	default:
	}
}
