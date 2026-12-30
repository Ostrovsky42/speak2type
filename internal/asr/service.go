package asr

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
)

// AudioWindow represents a chunk of audio to be transcribed.
type AudioWindow struct {
	SessionID uint64
	WindowID  uint64
	Samples   []float32 // 16kHz, mono
}

// TranscriptionChunk represents the result of transcription.
type TranscriptionChunk struct {
	SessionID uint64
	WindowID  uint64
	Text      string
	Language  string // "ru", "en", "uk", "auto"
	StartSec  float32
	EndSec    float32
	Prob      float32
	Error     error
}

// QueueCapacity is the number of waiting jobs, excluding the running job.
// A stopped recorder can wait for room instead of evicting queued audio.
const QueueCapacity = 3

// ASRService handles speech recognition through a pluggable provider.
// It keeps the queue/worker behavior stable for the session orchestrator.
type ASRService struct {
	mu       sync.RWMutex
	config   ASRConfig
	provider Provider

	// Dequeue and eviction share one lock, never held during inference.
	admission sync.Mutex
	ready     *sync.Cond
	jobs      []AudioWindow
	results   chan TranscriptionChunk

	started  bool
	stopOnce sync.Once
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

// NewASRService creates and initializes the ASR service.
func NewASRService(config ASRConfig) (*ASRService, error) {
	config = config.normalized()

	provider, err := newProvider(config)
	if err != nil {
		return nil, err
	}

	return newService(config, provider), nil
}

func newService(config ASRConfig, provider Provider) *ASRService {
	serviceCtx, cancel := context.WithCancel(context.Background())
	s := &ASRService{
		config:   config,
		provider: provider,
		jobs:     make([]AudioWindow, 0, QueueCapacity),
		results:  make(chan TranscriptionChunk, 10),
		ctx:      serviceCtx,
		cancel:   cancel,
	}
	s.ready = sync.NewCond(&s.admission)
	return s
}

// Start launches at most one worker for the lifetime of the service.
func (s *ASRService) Start() {
	s.admission.Lock()
	defer s.admission.Unlock()
	if s.started || s.ctx.Err() != nil {
		return
	}
	s.started = true
	s.wg.Go(s.workerLoop)
}

// Stop rejects further work, joins the worker and any ongoing reload, then
// releases the provider. Every concurrent caller waits for the same shutdown.
func (s *ASRService) Stop() {
	s.stopOnce.Do(func() {
		s.admission.Lock()
		s.cancel()
		s.jobs = nil
		s.ready.Broadcast()
		s.admission.Unlock()
		s.wg.Wait()

		s.mu.Lock()
		releaseProvider(s.provider)
		s.provider = nil
		s.mu.Unlock()

		close(s.results)
	})
}

func releaseProvider(provider Provider) {
	if closer, ok := provider.(closeProvider); ok {
		_ = closer.Close()
	}
}

// Submit reports the number of queued windows displaced by this submission.
func (s *ASRService) Submit(window AudioWindow) (dropped int, err error) {
	evicted, err := s.SubmitTracked(window)
	if evicted != nil {
		return 1, err
	}
	return 0, err
}

// SubmitTracked never waits for inference or queue capacity. It returns the
// exact oldest pending window displaced by this submission, if any.
func (s *ASRService) SubmitTracked(window AudioWindow) (evicted *AudioWindow, err error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	if len(window.Samples) == 0 {
		return nil, errors.New("empty ASR audio window")
	}
	if len(s.jobs) == cap(s.jobs) {
		oldest := s.popLocked()
		evicted = &oldest
	}
	s.jobs = append(s.jobs, window)
	s.ready.Signal()
	return evicted, nil
}

// popLocked removes one window and clears its sample reference in the queue.
func (s *ASRService) popLocked() AudioWindow {
	window := s.jobs[0]
	s.jobs = slices.Delete(s.jobs, 0, 1)
	return window
}

// Results returns the channel with transcription results.
func (s *ASRService) Results() <-chan TranscriptionChunk {
	return s.results
}

func (s *ASRService) workerLoop() {
	for {
		s.admission.Lock()
		for len(s.jobs) == 0 && s.ctx.Err() == nil {
			s.ready.Wait()
		}
		if s.ctx.Err() != nil {
			s.admission.Unlock()
			return
		}
		window := s.popLocked()
		s.admission.Unlock()
		s.processWindow(window)
	}
}

func (s *ASRService) processWindow(window AudioWindow) {
	s.mu.RLock()
	languageMode := s.config.LanguageMode
	timeout := s.config.Timeout
	provider := s.provider
	sampleRate := s.config.SampleRate

	ctx := s.ctx
	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}

	text, err := provider.Transcribe(ctx, window.Samples)
	cancel()
	s.mu.RUnlock()

	// Count every completion (including errors and silence) until shutdown.
	result := TranscriptionChunk{
		SessionID: window.SessionID,
		WindowID:  window.WindowID,
		Language:  languageMode,
		EndSec:    float32(len(window.Samples)) / float32(sampleRate),
	}
	if err != nil {
		result.Error = fmt.Errorf("processing failed: %w", err)
	} else {
		result.Text = text
		result.Prob = 1
	}
	select {
	case s.results <- result:
	case <-s.ctx.Done():
	}
}

// Reconfigure swaps the active ASR provider while keeping queues and workers alive.
func (s *ASRService) Reconfigure(config ASRConfig) error {
	return s.reconfigure(config, newProvider)
}

func (s *ASRService) reconfigure(config ASRConfig, load func(ASRConfig) (Provider, error)) error {
	s.admission.Lock()
	if err := s.ctx.Err(); err != nil {
		s.admission.Unlock()
		return err
	}
	s.wg.Add(1)
	s.admission.Unlock()
	defer s.wg.Done()

	config = config.normalized()

	provider, err := load(config)
	if err != nil {
		return err
	}

	s.mu.Lock()
	if err := s.ctx.Err(); err != nil {
		s.mu.Unlock()
		releaseProvider(provider)
		return err
	}
	oldProvider := s.provider
	s.config = config
	s.provider = provider
	s.mu.Unlock()

	releaseProvider(oldProvider)
	return nil
}

// Config returns a snapshot of the active ASR configuration.
func (s *ASRService) Config() ASRConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.config
}

// SetLanguageMode updates the ASR language mode at runtime.
func (s *ASRService) SetLanguageMode(lang string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if setter, ok := s.provider.(languageSetter); ok {
		if err := setter.SetLanguageMode(lang); err != nil {
			return err
		}
	}
	s.config.LanguageMode = lang
	return nil
}

// LanguageMode returns the current ASR language mode.
func (s *ASRService) LanguageMode() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.config.LanguageMode
}
