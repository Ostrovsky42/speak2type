package config

import "strings"

const (
	TinyASRModel = "models/en-ru-uk.tzf"
	WhisperModel = "models/ggml-base.bin"
)

// ResolveASR applies CLI overrides once. Only legacy local configurations
// migrate the old ggml-base default. An explicit model always wins.
func (a ASRConfig) ResolveASR(providerOverride, modelOverride string) (string, string) {
	provider := strings.ToLower(strings.TrimSpace(a.Provider))
	path := strings.TrimSpace(a.ModelPath)
	explicit := strings.ToLower(strings.TrimSpace(providerOverride))
	if explicit != "" {
		provider = explicit
	}
	if model := strings.TrimSpace(modelOverride); model != "" {
		if explicit == "" || explicit == "local" {
			provider = "tinyasr"
			if strings.HasSuffix(strings.ToLower(model), ".bin") {
				provider = "whisper"
			}
		}
		return provider, model
	}
	isGGML := strings.HasSuffix(strings.ToLower(path), ".bin")
	if provider == "" || provider == "local" {
		provider = "tinyasr"
		if isGGML && path != WhisperModel {
			provider = "whisper"
		}
	}
	switch provider {
	case "tinyasr":
		if path == "" || isGGML {
			path = a.TinyASRModelPath
			if path == "" {
				path = TinyASRModel
			}
		}
	case "whisper":
		if path == "" || strings.HasSuffix(strings.ToLower(path), ".tzf") {
			path = a.WhisperModelPath
			if path == "" {
				path = WhisperModel
			}
		}
	}
	return provider, path
}
