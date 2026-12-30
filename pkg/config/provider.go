package config

import "strings"

// SelectProvider changes the saved preference only on explicit selection.
// Migrate shared cloud defaults when moving between the two providers.
func (a *ASRConfig) SelectProvider(provider string) {
	// Preserve a custom local pack across round trips through another engine.
	current, path := a.ResolveASR("", "")
	switch current {
	case "tinyasr":
		a.TinyASRModelPath = path
	case "whisper":
		a.WhisperModelPath = path
	}
	a.Provider, a.ModelPath = a.ResolveASR(provider, "")
	switch a.Provider {
	case "openai":
		if a.Model == "" || strings.HasPrefix(a.Model, "whisper-") {
			a.Model = "gpt-4o-mini-transcribe"
		}
		if a.APIKeyEnv == "" || a.APIKeyEnv == "GROQ_API_KEY" {
			a.APIKeyEnv = "OPENAI_API_KEY"
		}
	case "groq":
		if a.Model == "" || strings.HasPrefix(a.Model, "gpt-") {
			a.Model = "whisper-large-v3-turbo"
		}
		if a.APIKeyEnv == "" || a.APIKeyEnv == "OPENAI_API_KEY" {
			a.APIKeyEnv = "GROQ_API_KEY"
		}
	}
}
