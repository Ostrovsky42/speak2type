package session

import (
	"errors"

	"github.com/Ostrovsky42/speak2type/internal/event"
	"github.com/Ostrovsky42/speak2type/internal/input"
)

// Include the in-flight job in the bound. Only this worker may manipulate
// focus, keys and the clipboard once CaptureTargetWindow has run.
const maxPendingInput = 8

type pasteJob struct {
	sessionID uint64
	windowID  uint64
	text      string
}

func (o *Orchestrator) queuePasteLocked(job pasteJob) {
	switch {
	case o.inputFailed:
		o.windowFinishedLocked(job.windowID, "input_suspended", true)
	case o.pendingInput >= maxPendingInput:
		o.windowFinishedLocked(job.windowID, "input_overflow", true)
		o.failLocked("input_overflow", "paste queue full, text is incomplete", "check the target editor")
	default:
		// Capacity equals the bound, including any job already being pasted.
		o.pendingInput++
		o.pastes <- job
	}
}

func (o *Orchestrator) inputLoop() {
	for {
		select {
		case <-o.ctx.Done():
			return
		case job := <-o.pastes:
			o.runPaste(job)
		}
	}
}

func (o *Orchestrator) runPaste(job pasteJob) {
	o.mu.Lock()
	if o.closed || o.asrEnded || job.sessionID != o.sessionID || o.inputFailed {
		outcome := "cancelled"
		if o.inputFailed {
			outcome = "input_suspended"
		}
		o.pendingInput--
		o.windowFinishedLocked(job.windowID, outcome, true)
		o.finishLocked()
		o.mu.Unlock()
		return
	}
	start := event.Event{Type: event.TypeInjectionStarted, WindowID: job.windowID}
	if o.state == StateProcessing {
		start.State = event.StateInjecting
	}
	o.publishLocked(start)
	o.mu.Unlock()

	code, err := o.paste(job.text)

	o.mu.Lock()
	defer o.mu.Unlock()
	o.pendingInput--
	if err != nil {
		// A focus or clipboard failure invalidates the rest of this session's
		// automatic input. Never silently retarget subsequent phrases.
		o.inputFailed = true
		o.windowFinishedLocked(job.windowID, code, true)
		o.failLocked(code, err.Error(), "check input permissions and target window")
	} else {
		o.publishLocked(event.Event{Type: event.TypeInjectionFinished, WindowID: job.windowID})
		o.windowFinishedLocked(job.windowID, "input_complete", false)
	}
	o.finishLocked()
}

func (o *Orchestrator) paste(text string) (string, error) {
	in := o.deps.Input
	if in == nil {
		return "inject_unavailable", errors.New("input injector unavailable")
	}
	if !o.conf.DisableFocusGuard {
		if err := in.FocusTargetWindow(); err != nil {
			if errors.Is(err, input.ErrInjectionDisabled) {
				return "inject_unavailable", err
			}
			return "focus_guard", err
		}
		if !in.IsTargetWindowActive() {
			return "focus_guard", errors.New("captured target window is not active")
		}
	}
	select {
	case <-o.ctx.Done():
		return "cancelled", errors.New("dictation cancelled")
	default:
	}
	if err := in.PasteContext(o.ctx, text+" ", !o.conf.NoRestore); err != nil {
		if errors.Is(err, input.ErrInjectionDisabled) {
			return "inject_unavailable", err
		}
		return "inject_failed", err
	}
	return "", nil
}
