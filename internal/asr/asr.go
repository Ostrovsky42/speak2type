package asr

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Ostrovsky42/speak2type/pkg/config"
)

const (
	ProviderTinyASR = "tinyasr"
	ProviderWhisper = "whisper"
	ProviderLocal   = "local"
	ProviderOpenAI  = "openai"
	ProviderGroq    = "groq"
)

// Provider is the common contract for speech recognition backends.
type Provider interface {
	Transcribe(ctx context.Context, wavSamples []float32) (string, error)
}

type languageSetter interface {
	SetLanguageMode(lang string) error
}

type closeProvider interface {
	Close() error
}

// ASRConfig defines configuration for the ASR service.
type ASRConfig struct {
	Provider       string
	ModelPath      string
	VADPath        string
	LIDPath        string
	Model          string
	Endpoint       string
	APIKey         string
	OpenAIAPIKey   string
	GroqAPIKey     string
	APIKeyEnv      string
	LanguageMode   string // "auto", "ru", "en", "uk"
	Prompt         string
	ResponseFormat string
	Threads        int // Default: 4
	SampleRate     int // Default: 16000
	Timeout        time.Duration
}

// DefaultConfig returns a safe default configuration.
func DefaultConfig() ASRConfig {
	return ASRConfig{
		Provider:       ProviderTinyASR,
		ModelPath:      config.TinyASRModel,
		VADPath:        "models/silero_vad.onnx",
		LIDPath:        "models/tinylid.bin",
		LanguageMode:   "auto",
		ResponseFormat: "json",
		Threads:        4,
		SampleRate:     16000,
		Timeout:        30 * time.Second,
	}
}

func newProvider(config ASRConfig) (Provider, error) {
	path := strings.ToLower(config.ModelPath)
	switch {
	case config.Provider == ProviderWhisper && strings.HasSuffix(path, ".tzf"):
		return nil, fmt.Errorf("whisper.cpp requires a GGML model, got %q", config.ModelPath)
	case config.Provider == ProviderTinyASR && strings.HasSuffix(path, ".bin"):
		return nil, fmt.Errorf("local TinyASR requires a .tzf pack, got %q", config.ModelPath)
	}
	switch config.Provider {
	case ProviderTinyASR:
		return newTinyASRProvider(config)
	case ProviderWhisper:
		return NewLocalProvider(config)
	case ProviderOpenAI:
		return NewOpenAIProvider(config)
	case ProviderGroq:
		return NewGroqProvider(config)
	default:
		return nil, fmt.Errorf("unsupported ASR provider: %s", config.Provider)
	}
}

func (c ASRConfig) normalized() ASRConfig {
	c.Provider = strings.ToLower(strings.TrimSpace(c.Provider))
	if c.Provider == "" || c.Provider == ProviderLocal || c.ModelPath == "" {
		stored := config.ASRConfig{Provider: c.Provider, ModelPath: c.ModelPath}
		c.Provider, c.ModelPath = stored.ResolveASR("", "")
	}
	if c.SampleRate == 0 {
		c.SampleRate = 16000
	}
	return c
}
