package asr

import (
	"testing"

	"github.com/Ostrovsky42/speak2type/pkg/config"
)

func TestExplicitModelSurvivesNormalization(t *testing.T) {
	for _, tc := range []struct {
		saved, override, path, want string
		mismatch                    bool
	}{
		{"tinyasr", "", config.WhisperModel, "whisper", false},
		{"tinyasr", "", "large.bin", "whisper", false},
		{"groq", "", "other.tzf", "tinyasr", false},
		{"tinyasr", "tinyasr", config.WhisperModel, "tinyasr", true},
		{"whisper", "whisper", "other.tzf", "whisper", true},
	} {
		stored := config.ASRConfig{Provider: tc.saved}
		provider, path := stored.ResolveASR(tc.override, tc.path)
		cfg := ASRConfig{Provider: provider, ModelPath: path}
		got := cfg.normalized()
		if got.Provider != tc.want || got.ModelPath != tc.path {
			t.Errorf("%+v: got %q %q", tc, got.Provider, got.ModelPath)
		}
		if tc.mismatch {
			if _, err := newProvider(got); err == nil {
				t.Errorf("%+v: expected incompatible model error", tc)
			}
		}
	}
}
