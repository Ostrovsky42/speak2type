package config

import "strings"

const (
	TinyASRModel = "models/en-ru-uk.tzf"
	WhisperModel = "models/ggml-base.bin"
)

// ResolveASR applies command-line overrides without changing the saved settings.
// Old installs wrote the GGML base path even when no model was selected. Migrate
// that default, but keep an explicitly chosen custom GGML model on Whisper.
func (a ASRConfig) ResolveASR(providerOverride, modelOverride string) (string, string) {
	provider := strings.ToLower(strings.TrimSpace(a.Provider))
	path := strings.TrimSpace(a.ModelPath)
	if override := strings.ToLower(strings.TrimSpace(providerOverride)); override != "" {
		provider = override
	}
	override := strings.TrimSpace(modelOverride)
	if override != "" {
		path = override
	}
	if provider == "" || provider == "local" {
		provider = "tinyasr"
		if strings.HasSuffix(strings.ToLower(path), ".bin") && (override != "" || path != WhisperModel) {
			provider = "whisper"
		}
	}
	if override == "" {
		switch provider {
		case "tinyasr":
			if path == "" || path == WhisperModel || (providerOverride != "" && strings.HasSuffix(path, ".bin")) {
				path = TinyASRModel
			}
		case "whisper":
			if path == "" || strings.HasSuffix(path, ".tzf") {
				path = WhisperModel
			}
		}
	}
	return provider, path
}
