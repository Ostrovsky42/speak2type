package session

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/asr"
	"github.com/Ostrovsky42/speak2type/internal/audio"
	"github.com/Ostrovsky42/speak2type/internal/event"
	"github.com/Ostrovsky42/speak2type/internal/input"
	"github.com/Ostrovsky42/speak2type/internal/ipc"
	"github.com/Ostrovsky42/speak2type/internal/merger"
	"github.com/Ostrovsky42/speak2type/internal/vad"
)

// Config holds configuration for the orchestrator.
type Config struct {
	SampleRate        int
	ChunkSize         int
	NoRestore         bool
	DisableFocusGuard bool
}

// Dependencies aggregates the services required by the orchestrator.
type Dependencies struct {
	Audio  *audio.AudioService
	VAD    *vad.VADService
	Gate   *vad.Gate
	ASR    *asr.ASRService
	Merger *merger.MergerService
	Input  *input.KeyboardInjector
}

// EventType defines the type of event emitted by the orchestrator.
type EventType int

const (
	EventFullText    EventType = iota // Final merged text update
	EventStateChange                  // Session state changed
	EventError                        // Something went wrong
)

// Event represents an update from the session.
type Event struct {
	Type      EventType
	Text      string // Committed + Tentative
	Committed string
	Tentative string
	State     State
	Error     error
}

// Orchestrator coordinates the audio pipeline.
type Orchestrator struct {
	mu   sync.Mutex
	deps Dependencies
	conf Config

	state   State
	mode    Mode
	profile ProfileConfig

	events chan Event
	stop   chan struct{} // Signal to stop the main loop
	worker sync.WaitGroup

	ipc *ipc.Server
	bus event.Publisher

	// Pipeline state
	speechBuffer       []float32
	sessionAudioBuffer []float32
	isSpeaking         bool
	silenceStart       time.Time // Track silence duration

	pendingASR     int  // Counter for in-flight ASR jobs
	submittedAudio bool // A window was accepted during this session, even if already drained

	committedLen          int
	transcriptionFinished bool
	sessionFailed         bool

	// Pre-roll buffer (stores recent silence chunks)
	preRollBuffer [][]float32
	preRollLimit  int

	focusWindow string // Identifier of the window active when session started
}

// NewOrchestrator creates a new session orchestrator.
func NewOrchestrator(cfg Config, deps Dependencies) *Orchestrator {
	return &Orchestrator{
		deps:   deps,
		conf:   cfg,
		state:  StateIdle,
		events: make(chan Event, 100),
		stop:   make(chan struct{}),
		// 500ms pre-roll: 500ms / 32ms (approx) = ~16 chunks
		preRollLimit: 16,
		profile:      GetProfile(ProfileDictation),
	}
}

// Events returns the channel for session updates.
func (o *Orchestrator) Events() <-chan Event {
	return o.events
}

// Start launches the coordination loop.
func (o *Orchestrator) Start() {
	o.worker.Go(o.loop)
}

// Stop shuts down the orchestrator.
func (o *Orchestrator) Stop() {
	close(o.stop)
	o.worker.Wait()
}

// SetIPC registers an IPC server for broadcasting state
func (o *Orchestrator) SetIPC(s *ipc.Server) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ipc = s
}

// SetEventBus registers a publisher for UX events.
func (o *Orchestrator) SetEventBus(p event.Publisher) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.bus = p
}

func (o *Orchestrator) SetProfile(t ProfileType) {
	o.mu.Lock()
	defer o.mu.Unlock()

	p := GetProfile(t)
	o.profile = p
	o.deps.Gate.SetConfig(p.VAD)
	o.deps.Merger.SetMinStability(p.MergerMinStability)

	if o.ipc != nil {
		o.ipc.Broadcast("state", o.getIPCStateLocked())
	}
}

// ConfigureASR keeps every recording, including its queued windows, with
// one provider. StartSession takes the same lock, so it cannot race the swap.
func (o *Orchestrator) ConfigureASR(next asr.ASRConfig) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.state != StateIdle || o.pendingASR != 0 {
		return fmt.Errorf("finish dictation before changing ASR settings")
	}
	current := o.deps.ASR.Config()
	previousLang := current.LanguageMode
	current.LanguageMode = next.LanguageMode
	if current != next {
		if err := o.deps.ASR.Reconfigure(next); err != nil {
			return err
		}
	} else if previousLang != next.LanguageMode {
		if err := o.deps.ASR.SetLanguageMode(next.LanguageMode); err != nil {
			return err
		}
	}
	if o.ipc != nil {
		o.ipc.Broadcast("state", o.getIPCStateLocked())
	}
	return nil
}

// GetIPCState returns the current state in IPC format
func (o *Orchestrator) GetIPCState() ipc.StateInfo {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.getIPCStateLocked()
}

func (o *Orchestrator) getIPCStateLocked() ipc.StateInfo {
	var stateStr string
	switch o.state {
	case StateIdle:
		stateStr = "idle"
	case StateListening:
		stateStr = "listening"
	case StateProcessing:
		stateStr = "processing"
	default:
		stateStr = "unknown"
	}

	var active asr.ASRConfig
	if o.deps.ASR != nil {
		active = o.deps.ASR.Config()
	}
	return ipc.StateInfo{
		State:       stateStr,
		Recording:   o.state == StateListening,
		Language:    active.LanguageMode,
		Provider:    active.Provider,
		Profile:     string(o.profile.Name),
		PendingASR:  o.pendingASR,
		FocusWindow: o.focusWindow,
	}
}

func (o *Orchestrator) Toggle() error {
	o.mu.Lock()
	state := o.state
	o.mu.Unlock()

	if state == StateIdle {
		return o.StartSession(ModeContinuous)
	} else if state == StateListening {
		o.StopSession()
		return nil
	}
	return fmt.Errorf("cannot toggle in state: %s", state)
}

// StartSession begins a new recording session.
func (o *Orchestrator) StartSession(mode Mode) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.state != StateIdle {
		return fmt.Errorf("session already active (state=%s)", o.state)
	}

	if o.pendingASR != 0 {
		return fmt.Errorf("cannot start session: ASR still draining (%d pending)", o.pendingASR)
	}

	// Reset components
	if err := o.deps.VAD.ResetState(); err != nil {
		return fmt.Errorf("reset VAD for new recording: %w", err)
	}
	o.deps.Gate.Reset()
	o.deps.Merger.Reset()
	o.speechBuffer = nil
	o.sessionAudioBuffer = nil
	o.submittedAudio = false
	o.isSpeaking = false
	o.preRollBuffer = nil
	o.committedLen = 0
	o.transcriptionFinished = false
	o.sessionFailed = false

	// Capture the target window so paste can return there after long ASR processing.
	if o.deps.Input != nil {
		o.focusWindow = o.deps.Input.CaptureTargetWindow()
		fmt.Printf(" [Orch] Focus captured: %s\n", o.focusWindow)
	}

	// Start Audio
	if err := o.deps.Audio.Start(); err != nil {
		return err
	}

	o.mode = mode
	o.setState(StateListening)
	o.publishEvent(event.Event{
		Type:  event.TypeRecordingStarted,
		Level: event.LevelInfo,
		State: event.StateRecording,
	})
	return nil
}

// StopSession ends the current session.
func (o *Orchestrator) StopSession() {
	o.mu.Lock()
	if o.state != StateListening {
		o.mu.Unlock()
		return
	}

	o.setState(StateProcessing)
	o.publishEvent(event.Event{
		Type:  event.TypeRecordingStopped,
		Level: event.LevelInfo,
		State: event.StateTranscribing,
	})
	o.publishEvent(event.Event{
		Type:  event.TypeTranscriptionStarted,
		Level: event.LevelInfo,
		State: event.StateTranscribing,
	})
	// Keep the transition and final submissions atomic with respect to result
	// accounting. A fast result must not finish the session before the tail is queued.
	_ = o.deps.Audio.Stop()
	if lost := o.deps.Audio.OverwrittenSamples(); lost > 0 {
		o.failLocked("audio_overflow", fmt.Sprintf("capture lost %d samples", lost), "repeat the missing speech")
	}
	o.appendCaptureTailLocked(o.deps.Audio.Drain())
	o.flushAudioLocked()
	if !o.submittedAudio {
		o.flushSessionAudioFallbackLocked()
	}
	done := o.pendingASR == 0
	o.mu.Unlock()

	if done {
		o.finishProcessing()
	}
}

// appendCaptureTailLocked routes unread samples from the stopped device once.
// A blocked paste can leave more than one full frame waiting in the ring.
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
	if !hasSpeech && samples < o.effectiveSampleRate()/4 {
		return
	}
	for _, frame := range pending {
		o.speechBuffer = append(o.speechBuffer, frame...)
	}
	o.speechBuffer = append(o.speechBuffer, tail...)
}

// setState updates the state and emits an event. (Caller must hold lock)
func (o *Orchestrator) setState(s State) {
	o.state = s
	evt := Event{
		Type:  EventStateChange,
		State: s,
	}
	o.events <- evt

	if o.ipc != nil {
		o.ipc.Broadcast("state", o.getIPCStateLocked())
	}
}

func (o *Orchestrator) publishEvent(evt event.Event) {
	if o.bus == nil {
		return
	}
	o.bus.Publish(evt)
}

func (o *Orchestrator) publishError(code, message, hint string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.failLocked(code, message, hint)
}

// Keep the first failure for the recording. A failing VAD may return an error
// on every frame, and later successful windows cannot repair missing audio.
func (o *Orchestrator) failLocked(code, message, hint string) {
	if o.sessionFailed {
		return
	}
	o.sessionFailed = true
	o.publishEvent(event.Event{
		Type:      event.TypeError,
		Level:     event.LevelError,
		State:     event.StateError,
		ErrorCode: code,
		Message:   message,
		Hint:      hint,
	})
}

// loop is the main coordination loop.
func (o *Orchestrator) loop() {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	chunk := make([]float32, o.conf.ChunkSize)

	for {
		select {
		case <-o.stop:
			return

		case res, ok := <-o.deps.ASR.Results():
			if !ok {
				err := fmt.Errorf("ASR results channel closed")
				o.events <- Event{Type: EventError, Error: err}
				o.mu.Lock()
				if o.state == StateListening {
					_ = o.deps.Audio.Stop()
				}
				o.failLocked("asr_results_closed", err.Error(), "restart the daemon")
				o.pendingASR = 0
				o.setState(StateIdle)
				o.mu.Unlock()
				return
			}
			if res.Error != nil {
				o.events <- Event{Type: EventError, Error: res.Error}
				o.publishError("asr_error", res.Error.Error(), "check models and CPU compatibility")
			}
			if res.Text == "" {
				fmt.Printf(" [Orch] ASR returned empty text (lang=%s)\n", res.Language)
			} else {
				committed, tentative := o.deps.Merger.ProcessFinalWindow(res.Text)

				if committed != "" {
					o.addCommittedLen(len(committed))
					o.injectText(committed)
				}

				if committed != "" || tentative != "" {
					o.emitFullText(committed, tentative)
				}
			}

			shouldFinalize := false
			o.mu.Lock()
			if o.pendingASR > 0 {
				o.pendingASR--
			}
			shouldFinalize = o.state == StateProcessing && o.pendingASR == 0
			o.mu.Unlock()

			if shouldFinalize {
				o.finishProcessing()
			}

		case <-ticker.C:
			// Keep one frame, including recurrent VAD and gate state, atomic
			// with respect to stop, restart and profile changes.
			o.mu.Lock()
			if o.state != StateListening {
				o.mu.Unlock()
				continue
			}

			stats := o.deps.Audio.GetStats()
			if stats.BufferStats.Available < o.conf.ChunkSize {
				o.mu.Unlock()
				continue
			}

			n := o.deps.Audio.Read(chunk)
			if n < o.conf.ChunkSize {
				o.mu.Unlock()
				continue
			}

			chunkCopy := make([]float32, len(chunk))
			copy(chunkCopy, chunk)

			prob, err := o.deps.VAD.Process(chunk)
			if err != nil {
				o.failLocked("vad_error", err.Error(), "check the VAD model and audio format")
				o.mu.Unlock()
				continue
			}

			_, active := o.deps.Gate.Process(prob)
			o.appendSessionAudioLocked(chunkCopy)

			if active {
				if !o.isSpeaking {
					fmt.Println(" [Orch] Speech START detected")
					o.isSpeaking = true
					// Prepend pre-roll
					for _, pr := range o.preRollBuffer {
						o.speechBuffer = append(o.speechBuffer, pr...)
					}
					o.preRollBuffer = nil
				}
				o.speechBuffer = append(o.speechBuffer, chunk...)
				if len(o.speechBuffer) > 16000*7 {
					o.flushAudioLocked()
				}
			} else {
				if o.isSpeaking {
					fmt.Println(" [Orch] Speech END detected")
					o.isSpeaking = false
					o.silenceStart = time.Now()
				}

				o.preRollBuffer = append(o.preRollBuffer, chunkCopy)
				if len(o.preRollBuffer) > o.preRollLimit {
					o.preRollBuffer = o.preRollBuffer[1:]
				}

				if len(o.speechBuffer) > 0 && time.Since(o.silenceStart) > 500*time.Millisecond {
					o.flushAudioLocked()
				}
			}
			o.mu.Unlock()
		}
	}
}

// flushAudioLocked submits the current VAD speech buffer to ASR and clears it.
func (o *Orchestrator) flushAudioLocked() {
	if len(o.speechBuffer) == 0 {
		return
	}
	o.submitAudioLocked(o.speechBuffer, "vad")
	o.speechBuffer = nil
}

func (o *Orchestrator) appendSessionAudioLocked(chunk []float32) {
	if o.submittedAudio {
		return // Fallback is only for sessions where VAD never submitted speech.
	}
	o.sessionAudioBuffer = append(o.sessionAudioBuffer, chunk...)
	maxSamples := o.conf.SampleRate * 30
	if maxSamples <= 0 {
		maxSamples = 16000 * 30
	}
	if overflow := len(o.sessionAudioBuffer) - maxSamples; overflow > 0 {
		o.sessionAudioBuffer = o.sessionAudioBuffer[overflow:]
	}
}

func (o *Orchestrator) flushSessionAudioFallbackLocked() {
	minSamples := o.conf.SampleRate / 4
	if minSamples <= 0 {
		minSamples = 16000 / 4
	}
	if len(o.sessionAudioBuffer) < minSamples {
		fmt.Printf(" [Orch] No VAD speech buffer and fallback audio too short: %d samples\n", len(o.sessionAudioBuffer))
		return
	}
	fmt.Printf(" [Orch] No VAD speech buffer; submitting full session fallback: %.2fs audio\n", float64(len(o.sessionAudioBuffer))/float64(o.effectiveSampleRate()))
	o.submitAudioLocked(o.sessionAudioBuffer, "session_fallback")
	o.sessionAudioBuffer = nil
}

func (o *Orchestrator) submitAudioLocked(samples []float32, source string) {
	buf := make([]float32, len(samples))
	copy(buf, samples)

	dropped, err := o.deps.ASR.Submit(asr.AudioWindow{Samples: buf})
	if dropped > 0 {
		o.failLocked("asr_overflow", "ASR queue full, speech was dropped", "repeat the missing speech")
		if dropped > o.pendingASR {
			o.pendingASR = 0
		} else {
			o.pendingASR -= dropped
		}
	}
	if err == nil {
		o.submittedAudio = true
		o.sessionAudioBuffer = nil
		o.pendingASR++
		fmt.Printf(" [Orch] Submitted %s audio to ASR: %.2fs (%d samples)\n", source, float64(len(buf))/float64(o.effectiveSampleRate()), len(buf))
	} else {
		o.events <- Event{Type: EventError, Error: err}
		o.failLocked("asr_submit_failed", err.Error(), "check model files and available memory")
	}
}

func (o *Orchestrator) effectiveSampleRate() int {
	if o.conf.SampleRate > 0 {
		return o.conf.SampleRate
	}
	return 16000
}

func (o *Orchestrator) addCommittedLen(n int) {
	if n <= 0 {
		return
	}
	o.mu.Lock()
	o.committedLen += n
	o.mu.Unlock()
}

func (o *Orchestrator) emitFullText(committed, tentative string) {
	full := committed
	if tentative != "" {
		if full != "" {
			full += " "
		}
		full += tentative
	}
	if full == "" {
		return
	}
	state := o.currentState()
	o.events <- Event{
		Type:      EventFullText,
		Text:      full,
		Committed: committed,
		Tentative: tentative,
		State:     state,
	}
}

func (o *Orchestrator) injectText(text string) {
	if text == "" {
		return
	}

	emitState := event.State("")
	o.mu.Lock()
	if o.state == StateProcessing && !o.sessionFailed {
		emitState = event.StateInjecting
	}
	o.mu.Unlock()

	o.publishEvent(event.Event{
		Type:  event.TypeInjectionStarted,
		Level: event.LevelInfo,
		State: emitState,
	})

	if o.deps.Input == nil {
		o.publishError("inject_unavailable", "input injector unavailable", "run on X11 or enable injection")
		return
	}

	if !o.conf.DisableFocusGuard {
		if err := o.deps.Input.FocusTargetWindow(); err != nil {
			if errors.Is(err, input.ErrInjectionDisabled) {
				o.publishError("inject_unavailable", "input injection disabled", "enable injection permissions or avoid Wayland without --force-wayland-inject")
			} else {
				errMsg := fmt.Sprintf("focus guard: failed to activate captured target window %q: %v", o.focusWindow, err)
				o.events <- Event{Type: EventError, Text: text, Error: fmt.Errorf("%s", errMsg)}
				o.publishError("focus_guard", errMsg, "start recording from the target app with the hotkey, or disable focus guard")
			}
			return
		}
		if !o.deps.Input.IsTargetWindowActive() {
			currentWindow := o.deps.Input.GetActiveWindow()
			errMsg := fmt.Sprintf("focus guard: captured target window %q is not active (current %q, injection cancelled)", o.focusWindow, currentWindow)
			o.events <- Event{Type: EventError, Text: text, Error: fmt.Errorf("%s", errMsg)}
			o.publishError("focus_guard", errMsg, "start recording from the target app with the hotkey, or disable focus guard")
			return
		}
	}

	if err := o.deps.Input.Paste(text+" ", !o.conf.NoRestore); err != nil {
		if errors.Is(err, input.ErrInjectionDisabled) {
			o.publishError("inject_unavailable", "input injection disabled", "enable injection permissions or avoid Wayland without --force-wayland-inject")
		} else {
			o.publishError("inject_failed", err.Error(), "check permissions and active window focus")
		}
		return
	}

	o.publishEvent(event.Event{
		Type:  event.TypeInjectionFinished,
		Level: event.LevelInfo,
		State: emitState,
	})
}

func (o *Orchestrator) emitTranscriptionFinished() {
	o.mu.Lock()
	if o.transcriptionFinished {
		o.mu.Unlock()
		return
	}
	o.transcriptionFinished = true
	textLen := o.committedLen
	state := event.StateTranscribing
	if o.sessionFailed {
		state = event.StateError
	}
	o.mu.Unlock()

	o.publishEvent(event.Event{
		Type:    event.TypeTranscriptionFinished,
		Level:   event.LevelInfo,
		State:   state,
		TextLen: textLen,
	})
}

func (o *Orchestrator) currentState() State {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.state
}

func (o *Orchestrator) finishProcessing() {
	flushed := o.deps.Merger.Flush()
	if flushed != "" {
		o.addCommittedLen(len(flushed))
	}

	o.emitTranscriptionFinished()

	if flushed != "" {
		o.injectText(flushed)
		o.emitFullText(flushed, "")
	}

	o.mu.Lock()
	failed := o.sessionFailed
	shouldIdle := o.state == StateProcessing && o.pendingASR == 0
	o.mu.Unlock()

	if !failed {
		o.publishEvent(event.Event{
			Type:  event.TypeDone,
			Level: event.LevelInfo,
			State: event.StateDone,
		})
	}

	if shouldIdle {
		o.mu.Lock()
		o.setState(StateIdle)
		o.mu.Unlock()
	}
}
