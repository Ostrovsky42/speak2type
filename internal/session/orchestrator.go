package session

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/asr"
	"github.com/Ostrovsky42/speak2type/internal/event"
	"github.com/Ostrovsky42/speak2type/internal/ipc"
	"github.com/Ostrovsky42/speak2type/internal/merger"
	"github.com/Ostrovsky42/speak2type/internal/vad"
)

type Config struct {
	SampleRate        int
	ChunkSize         int
	NoRestore         bool
	DisableFocusGuard bool
}

// Capture supplies mono PCM. Drain consumes the unread tail after Stop.
type Capture interface {
	Start() error
	Stop() error
	Available() int
	Read([]float32) int
	Drain() []float32
	OverwrittenSamples() uint64
}

type Detector interface {
	ResetState() error
	Process([]float32) (float32, error)
}

// Recognizer returns one ordered result per accepted, non-evicted window.
type Recognizer interface {
	SubmitTracked(asr.AudioWindow) (*asr.AudioWindow, error)
	Results() <-chan asr.TranscriptionChunk
	Config() asr.ASRConfig
	Reconfigure(asr.ASRConfig) error
	SetLanguageMode(string) error
}

type Injector interface {
	CaptureTargetWindow() string
	FocusTargetWindow() error
	IsTargetWindowActive() bool
	PasteContext(context.Context, string, bool) error
}

type Dependencies struct {
	Audio  Capture
	VAD    Detector
	Gate   *vad.Gate
	ASR    Recognizer
	Merger *merger.MergerService
	Input  Injector
}

type EventType int

const (
	EventFullText EventType = iota
	EventStateChange
	EventError
)

type Event struct {
	Type      EventType
	SessionID uint64
	WindowID  uint64
	Text      string
	Committed string
	Tentative string
	State     State
	Error     error
}

// The coordinator owns recording state under mu. No clipboard, focus change,
// keypress, or wait for an ASR result is performed under this lock.
type Orchestrator struct {
	mu        sync.Mutex
	deps      Dependencies
	conf      Config
	state     State
	mode      Mode
	profile   ProfileConfig
	dictation vad.GateConfig

	events   chan Event
	pastes   chan pasteJob
	ctx      context.Context
	cancel   context.CancelFunc
	worker   sync.WaitGroup
	stopOnce sync.Once
	started  bool
	closed   bool
	asrEnded bool

	ipc *ipc.Server
	bus event.Publisher

	speechBuffer       []float32
	sessionAudioBuffer []float32
	preRollBuffer      [][]float32
	preRollLimit       int
	isSpeaking         bool
	submittedAudio     bool
	fallbackTruncated  bool

	sessionID             uint64
	windowCount           uint64
	finishedWindows       uint64
	failedWindows         uint64
	outstanding           []uint64
	pendingInput          int
	committedLen          int
	transcriptionFinished bool
	lastError             string
	inputFailed           bool
	focusWindow           string
}

func NewOrchestrator(cfg Config, deps Dependencies) *Orchestrator {
	if cfg.SampleRate <= 0 {
		cfg.SampleRate = 16000
	}
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = 512
	}
	profile := GetProfile(ProfileDictation)
	if deps.Gate == nil {
		deps.Gate = vad.NewGate(profile.VAD)
	}
	profile.VAD = deps.Gate.Config()
	if deps.Merger == nil {
		deps.Merger = merger.NewMergerService(merger.DefaultConfig())
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Orchestrator{
		deps:      deps,
		conf:      cfg,
		state:     StateIdle,
		events:    make(chan Event, 100),
		pastes:    make(chan pasteJob, maxPendingInput),
		ctx:       ctx,
		cancel:    cancel,
		profile:   profile,
		dictation: profile.VAD,
	}
}

func (o *Orchestrator) Events() <-chan Event { return o.events }

func (o *Orchestrator) Start() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.started {
		return
	}
	o.started = true
	o.worker.Go(o.loop)
	o.worker.Go(o.inputLoop)
}

// Stop is process shutdown. Unlike StopSession it cancels pending work,
// lets an already started shortcut release its modifier, and joins both loops.
func (o *Orchestrator) Stop() {
	o.stopOnce.Do(func() {
		o.mu.Lock()
		o.closed = true
		o.cancel()
		if o.state != StateIdle {
			o.abortLocked("session_cancelled", "dictation interrupted by shutdown")
		}
		o.mu.Unlock()

		o.worker.Wait()
		o.mu.Lock()
		close(o.pastes)
		for job := range o.pastes {
			o.pendingInput--
			o.windowFinishedLocked(job.windowID, "cancelled", true)
		}
		o.finishLocked()
		close(o.events)
		o.mu.Unlock()
	})
}

func (o *Orchestrator) SetIPC(s *ipc.Server) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ipc = s
}

func (o *Orchestrator) SetEventBus(p event.Publisher) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.bus = p
}

func (o *Orchestrator) SetProfile(t ProfileType) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if t != ProfileDictation && t != ProfileCommands {
		return fmt.Errorf("unknown profile %q", t)
	}
	if o.closed || o.state != StateIdle {
		return errors.New("finish dictation before changing the profile")
	}
	o.profile = GetProfile(t)
	if t == ProfileDictation {
		o.profile.VAD = o.dictation
	}
	o.deps.Gate.SetConfig(o.profile.VAD)
	o.deps.Merger.SetMinStability(o.profile.MergerMinStability)
	o.broadcastLocked()
	return nil
}

func (o *Orchestrator) ConfigureASR(next asr.ASRConfig) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.asrEnded || o.state != StateIdle || len(o.outstanding) != 0 || o.pendingInput != 0 {
		return errors.New("finish dictation before changing ASR settings")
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
	o.broadcastLocked()
	return nil
}

func (o *Orchestrator) GetIPCState() ipc.StateInfo {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.getIPCStateLocked()
}

func (o *Orchestrator) getIPCStateLocked() ipc.StateInfo {
	var active asr.ASRConfig
	if o.deps.ASR != nil {
		active = o.deps.ASR.Config()
	}
	return ipc.StateInfo{
		State:           [...]string{"idle", "listening", "processing"}[o.state],
		Recording:       o.state == StateListening,
		Language:        active.LanguageMode,
		Provider:        active.Provider,
		Profile:         string(o.profile.Name),
		SessionID:       o.sessionID,
		WindowCount:     o.windowCount,
		FinishedWindows: o.finishedWindows,
		FailedWindows:   o.failedWindows,
		PendingASR:      len(o.outstanding),
		PendingInput:    o.pendingInput,
		LastError:       o.lastError,
		FocusWindow:     o.focusWindow,
	}
}

func (o *Orchestrator) broadcastLocked() {
	if o.ipc != nil {
		o.ipc.Broadcast("state", o.getIPCStateLocked())
	}
}

var ErrProcessing = errors.New("previous recording still processing")

func (o *Orchestrator) Toggle() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch o.state {
	case StateIdle:
		return o.startLocked(ModeContinuous)
	case StateListening:
		o.stopSessionLocked()
		return nil
	default:
		return ErrProcessing
	}
}

func (o *Orchestrator) StartSession(mode Mode) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.startLocked(mode)
}

func (o *Orchestrator) startLocked(mode Mode) error {
	if !o.started || o.closed || o.asrEnded {
		return errors.New("dictation service is not running")
	}
	if o.state != StateIdle || len(o.outstanding) != 0 || o.pendingInput != 0 {
		return fmt.Errorf("session still active (state=%s)", o.state)
	}
	if err := o.deps.VAD.ResetState(); err != nil {
		return fmt.Errorf("reset VAD: %w", err)
	}
	var target string
	if o.deps.Input != nil {
		target = o.deps.Input.CaptureTargetWindow()
	}
	if err := o.deps.Audio.Start(); err != nil {
		return err
	}

	o.resetCaptureLocked()
	o.deps.Merger.Reset()
	o.focusWindow = target
	o.sessionID++
	o.windowCount, o.finishedWindows, o.failedWindows = 0, 0, 0
	o.committedLen = 0
	o.transcriptionFinished = false
	o.lastError = ""
	o.inputFailed = false
	o.mode = mode
	o.setStateLocked(StateListening)
	o.publishLocked(event.Event{Type: event.TypeRecordingStarted, State: event.StateRecording})
	return nil
}

func (o *Orchestrator) StopSession() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.state == StateListening {
		o.stopSessionLocked()
	}
}

func (o *Orchestrator) stopSessionLocked() {
	o.setStateLocked(StateProcessing)
	o.publishLocked(event.Event{Type: event.TypeRecordingStopped, State: event.StateTranscribing})
	o.publishLocked(event.Event{Type: event.TypeTranscriptionStarted, State: event.StateTranscribing})
	if err := o.deps.Audio.Stop(); err != nil {
		o.failLocked("capture_stop", err.Error(), "check microphone status")
	}
	if lost := o.deps.Audio.OverwrittenSamples(); lost > 0 {
		o.failLocked("audio_overflow", fmt.Sprintf("capture lost %d samples", lost), "repeat missing speech")
	}
	// A burst and a paced recording must produce the same windows. Only
	// the last incomplete frame bypasses the fixed-size detector.
	tail := o.deps.Audio.Drain()
	for len(tail) >= o.conf.ChunkSize {
		o.processFrameLocked(tail[:o.conf.ChunkSize])
		tail = tail[o.conf.ChunkSize:]
	}
	o.appendCaptureTailLocked(tail)
	o.flushAudioLocked()
	if !o.submittedAudio {
		o.flushSessionAudioFallbackLocked()
	}
	o.finishLocked()
}

func (o *Orchestrator) loop() {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	chunk := make([]float32, o.conf.ChunkSize)
	results := o.deps.ASR.Results()
	for {
		select {
		case <-o.ctx.Done():
			return
		case res, ok := <-results:
			o.mu.Lock()
			if !ok {
				o.asrEnded = true
				if !o.closed && o.state != StateIdle {
					o.abortLocked("asr_results_closed", "ASR results channel closed")
				}
				o.mu.Unlock()
				return
			}
			o.acceptResultLocked(res)
			o.mu.Unlock()
		case <-ticker.C:
			// Bound catch-up work and release the lock between frames.
			for range 4 {
				o.mu.Lock()
				ready := o.state == StateListening && o.deps.Audio.Available() >= len(chunk)
				if ready {
					if n := o.deps.Audio.Read(chunk); n == len(chunk) {
						o.processFrameLocked(chunk)
					} else {
						o.failLocked("capture_read", "short audio frame", "check microphone status")
						ready = false
					}
				}
				o.mu.Unlock()
				if !ready {
					break
				}
			}
		}
	}
}
