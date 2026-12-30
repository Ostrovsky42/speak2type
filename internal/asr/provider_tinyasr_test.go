//go:build tinyasr && cgo

package asr

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestTinyASRWords(t *testing.T) {
	var text strings.Builder
	for _, part := range []string{
		`[{"text":"Привіт","start":0.2,"end":0.6},{"text":",","join":true}]`,
		`[]`,
		`[{"text":"світе!"},{"text":"Hello"},{"text":"!" ,"join":true}]`,
	} {
		if err := appendTinyASRWords(&text, part); err != nil {
			t.Fatal(err)
		}
	}
	if got := text.String(); got != "Привіт, світе! Hello!" {
		t.Fatalf("unexpected transcript %q", got)
	}
	if err := appendTinyASRWords(&text, "{"); err == nil {
		t.Fatal("malformed decoder output accepted")
	}
}

func TestTinyASRLifecycle(t *testing.T) {
	t.Chdir("../..")
	cfg := DefaultConfig()
	cfg.Prompt = "Speak2Type"
	service, err := NewASRService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Stop()
	p := service.provider
	silence := make([]float32, 32000)
	for _, lang := range []string{"ru", "en", "uk", "auto"} {
		if err := service.SetLanguageMode(lang); err != nil {
			t.Fatal(err)
		}
		if text, err := p.Transcribe(t.Context(), silence); err != nil || text != "" {
			t.Fatalf("%s silence returned %q, %v", lang, text, err)
		}
	}
	if err := service.SetLanguageMode("fr"); err == nil || service.LanguageMode() != "auto" {
		t.Fatal("invalid language must leave the previous mode intact")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Transcribe(ctx, silence); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request: got %v", err)
	}
	cfg.ModelPath = "missing.tzf"
	if err := service.Reconfigure(cfg); err == nil || service.provider != p {
		t.Fatal("failed reload must preserve the active model")
	}
	cfg = DefaultConfig()
	cfg.SampleRate = 48000
	if err := service.Reconfigure(cfg); err == nil {
		t.Fatal("wrong sample rate accepted")
	}
	cfg.SampleRate = 16000
	cfg.LIDPath = "missing.bin"
	cfg.LanguageMode = "ru"
	if err := service.Reconfigure(cfg); err != nil {
		t.Fatalf("fixed language should not require TinyLID: %v", err)
	}
	if _, err := p.Transcribe(t.Context(), silence); err == nil {
		t.Fatal("old decoder still usable after swap")
	}
	if err := service.SetLanguageMode("auto"); err == nil || service.LanguageMode() != "ru" {
		t.Fatal("failed TinyLID load replaced the active language")
	}
}
