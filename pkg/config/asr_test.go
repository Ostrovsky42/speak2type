package config

import "testing"

func TestResolveASR(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		provider, path, providerFlag, modelFlag, wantProvider, wantPath string
	}{
		{"", "", "", "", "tinyasr", TinyASRModel},
		{"local", WhisperModel, "", "", "tinyasr", TinyASRModel},
		{"local", "models/large.bin", "", "", "whisper", "models/large.bin"},
		{"local", "models/large.bin", "tinyasr", "", "tinyasr", TinyASRModel},
		{"tinyasr", TinyASRModel, "whisper", "", "whisper", WhisperModel},
		{"local", WhisperModel, "local", WhisperModel, "whisper", WhisperModel},
		{"groq", WhisperModel, "", "", "groq", WhisperModel},
		{"openai", WhisperModel, "tinyasr", "custom.tzf", "tinyasr", "custom.tzf"},
	} {
		cfg := ASRConfig{Provider: tc.provider, ModelPath: tc.path}
		provider, path := cfg.ResolveASR(tc.providerFlag, tc.modelFlag)
		if provider != tc.wantProvider || path != tc.wantPath {
			t.Errorf("%+v resolved to %q, %q", tc, provider, path)
		}
	}
}

func TestUkrainianConfig(t *testing.T) {
	cfg := Default()
	cfg.ASR.LanguageMode = "uk"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSelectProvider(t *testing.T) {
	cfg := Default().ASR
	cfg.SelectProvider("groq")
	cfg.SelectProvider("tinyasr")
	if cfg.Provider != "tinyasr" || cfg.ModelPath != TinyASRModel {
		t.Fatal("failed to return to the offline model")
	}
	cfg.SelectProvider("openai")
	if cfg.APIKeyEnv != "OPENAI_API_KEY" || cfg.Model != "gpt-4o-mini-transcribe" {
		t.Fatal("unexpected OpenAI provider defaults")
	}
	cfg.SelectProvider("groq")
	if cfg.APIKeyEnv != "GROQ_API_KEY" || cfg.Model != "whisper-large-v3-turbo" {
		t.Fatal("unexpected Groq provider defaults")
	}
}

func TestProviderRoundTripKeepsBothLocalModels(t *testing.T) {
	cfg := ASRConfig{Provider: "local", ModelPath: "models/large.bin"}
	cfg.SelectProvider("tinyasr")
	cfg.ModelPath = "models/other.tzf"
	cfg.SelectProvider("groq")
	cfg.SelectProvider("whisper")
	if cfg.ModelPath != "models/large.bin" {
		t.Fatalf("lost custom GGML path: %q", cfg.ModelPath)
	}
	cfg.SelectProvider("tinyasr")
	if cfg.ModelPath != "models/other.tzf" {
		t.Fatalf("lost custom TinyASR path: %q", cfg.ModelPath)
	}
}
