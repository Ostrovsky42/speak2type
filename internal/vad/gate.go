package vad

import "time"

// GateState represents the current state of the VAD gate.
type GateState int

const (
	StateSilence GateState = iota
	StateSpeech
)

// GateEvent represents a transition event emitted by the gate.
type GateEvent int

const (
	EventNone        GateEvent = iota
	EventSpeechStart           // Transition Silence -> Speech
	EventSpeechEnd             // Transition Speech -> Silence
)

// Gate implements hysteresis logic for stable voice activity detection.
// It filters raw probability outputs to prevent rapid toggling and enforces
// minimum duration constraints for speech and silence.
type Gate struct {
	config         GateConfig
	state          GateState
	sampleRate     int
	pendingSamples int64 // Continuous evidence for the opposite state
	pendingFrames  int   // Speech frames available to recover from pre-roll
}

// GateConfig defines parameters for the hysteresis gate.
type GateConfig struct {
	ThresholdStart     float32       // Probability to start speech (e.g., 0.5)
	ThresholdEnd       float32       // Probability to end speech (e.g., 0.3)
	MinSpeechDuration  time.Duration // Minimum duration to consider as speech (e.g., 300ms)
	MinSilenceDuration time.Duration // Minimum duration to consider as silence (e.g., 500ms)
}

// DefaultGateConfig returns production-ready defaults.
func DefaultGateConfig() GateConfig {
	return GateConfig{
		ThresholdStart:     0.5,
		ThresholdEnd:       0.35,
		MinSpeechDuration:  300 * time.Millisecond,
		MinSilenceDuration: 500 * time.Millisecond,
	}
}

// Config returns the current gate thresholds.
func (g *Gate) Config() GateConfig {
	return g.config
}

// SetConfig preserves confirmed speech but re-evaluates pending transitions
// from scratch when thresholds change.
func (g *Gate) SetConfig(config GateConfig) {
	if g.config != config {
		g.config = config
		g.clearPending()
	}
}

// NewGate creates a new VAD gate with the given configuration.
func NewGate(config GateConfig) *Gate {
	return &Gate{config: config}
}

// Process handles a default 32 ms Silero frame.
func (g *Gate) Process(probability float32) (GateEvent, bool) {
	return g.ProcessFrame(probability, 512, 16000)
}

// ProcessFrame uses the duration of captured audio, including this frame.
// Scheduling delays and processing a backlog must not change the decision.
func (g *Gate) ProcessFrame(probability float32, samples, sampleRate int) (GateEvent, bool) {
	active := g.state == StateSpeech
	if samples <= 0 || sampleRate <= 0 {
		return EventNone, active
	}
	if g.sampleRate != sampleRate {
		g.clearPending()
		g.sampleRate = sampleRate
	}

	matches := probability >= g.config.ThresholdStart
	minimum := g.config.MinSpeechDuration
	if active {
		matches = probability < g.config.ThresholdEnd
		minimum = g.config.MinSilenceDuration
	}
	if !matches {
		g.clearPending()
		return EventNone, active
	}

	g.pendingSamples += int64(samples)
	if !active {
		g.pendingFrames++
	}
	if g.pendingSamples < minimumSamples(minimum, sampleRate) {
		return EventNone, active
	}

	g.clearPending()
	if active {
		g.state = StateSilence
		return EventSpeechEnd, false
	}
	g.state = StateSpeech
	return EventSpeechStart, true
}

// Round up once for the entire threshold, never once per audio frame.
func minimumSamples(duration time.Duration, rate int) int64 {
	whole := int64(duration/time.Second) * int64(rate)
	fraction := int64(duration%time.Second) * int64(rate)
	return whole + (fraction+int64(time.Second)-1)/int64(time.Second)
}

func (g *Gate) clearPending() {
	g.pendingSamples = 0
	g.pendingFrames = 0
}

// Reset starts a new recording with no pending speech or silence.
func (g *Gate) Reset() {
	g.state = StateSilence
	g.clearPending()
}

// PendingSpeechFrames counts the unconfirmed speech at the end of pre-roll.
func (g *Gate) PendingSpeechFrames() int {
	return g.pendingFrames
}

// CurrentState returns the current stable state.
func (g *Gate) CurrentState() GateState {
	return g.state
}
