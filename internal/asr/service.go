package asr

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// AudioWindow represents a chunk of audio to be transcribed.
type AudioWindow struct {
	Samples []float32 // 16kHz, mono
}

// TranscriptionChunk represents the result of transcription.
type TranscriptionChunk struct {
	Text     string
	Language string // "ru", "en", "uk", "auto"
	StartSec float32
	EndSec   float32
	Prob     float32
	Error    error
}

// ASRService handles speech recognition through a pluggable provider.
// It keeps the queue/worker behavior stable for the session orchestrator.
type ASRService struct {
	mu       sync.RWMutex
	config   ASRConfig
	provider Provider

	// Worker channels
	jobs    chan AudioWindow
	results chan TranscriptionChunk

	// Admission never waits for the provider lock held during inference.
	admission sync.Mutex
	started   bool
	stopOnce  sync.Once
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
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
	return &ASRService{
		config:   config,
		provider: provider,
		jobs:     make(chan AudioWindow, 3),
		results:  make(chan TranscriptionChunk, 10),
		ctx:      serviceCtx,
		cancel:   cancel,
	}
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
		s.admission.Unlock()
		s.wg.Wait()

		s.mu.Lock()
		releaseProvider(s.provider)
		s.provider = nil
		s.mu.Unlock()

		close(s.jobs)
		for range s.jobs {
			// Discard queued audio after cancellation.
		}
		close(s.results)
	})
}

func releaseProvider(provider Provider) {
	if closer, ok := provider.(closeProvider); ok {
		_ = closer.Close()
	}
}

// Submit adds an audio window to the processing queue.
// If the queue is full, it drops the OLDEST item to maintain real-time responsiveness.
// This is a non-blocking call and returns how many queued windows were dropped.
func (s *ASRService) Submit(window AudioWindow) (dropped int, err error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	if len(window.Samples) == 0 {
		return 0, errors.New("empty ASR audio window")
	}
	select {
	case s.jobs <- window:
		return 0, nil
	default:
	}

	// Queue is full. Drop oldest queued item.
	select {
	case <-s.jobs:
		dropped = 1
	default:
	}

	// Try push again
	select {
	case s.jobs <- window:
		return dropped, nil
	default:
		return dropped, errors.New("queue full, dropped oldest but still failed to push")
	}
}

// Results returns the channel with transcription results.
func (s *ASRService) Results() <-chan TranscriptionChunk {
	return s.results
}

func (s *ASRService) workerLoop() {
	for s.ctx.Err() == nil {
		select {
		case <-s.ctx.Done():
			return
		case window := <-s.jobs:
			s.processWindow(window)
		}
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
		Text:     text,
		Language: languageMode,
		StartSec: 0,
		EndSec:   float32(len(window.Samples)) / float32(sampleRate),
		Prob:     1.0,
	}
	if err != nil {
		result = TranscriptionChunk{Error: fmt.Errorf("processing failed: %w", err)}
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
