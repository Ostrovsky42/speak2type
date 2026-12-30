//go:build tinyasr && cgo

package e2e

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/asr"
	"github.com/Ostrovsky42/speak2type/internal/audio"
)

// The pinned speech fixture is fetched by make test-speech and in CI.
// It stays out of the repository and distribution.
func TestTinyASRSpeech(t *testing.T) {
	t.Chdir(findProjectRoot())
	path := os.Getenv("SPEAK2TYPE_TEST_SPEECH")
	if path == "" {
		t.Skip("run make test-speech to include the spoken English fixture")
	}
	samples, err := audio.ReadWavFile(path)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := asr.NewASRService(asr.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	svc.Start()
	defer svc.Stop()
	for _, lang := range []string{"auto", "en"} {
		if err := svc.SetLanguageMode(lang); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if dropped, err := svc.Submit(asr.AudioWindow{Samples: samples}); dropped != 0 || err != nil {
			t.Fatalf("submit: dropped=%d err=%v", dropped, err)
		}
		select {
		case res := <-svc.Results():
			t.Logf("%s: %.2fs of speech in %v", lang, res.EndSec, time.Since(start))
			transcript := strings.ToLower(res.Text)
			if res.Error != nil || !strings.Contains(transcript, "country") || !strings.Contains(transcript, "fellow") {
				t.Fatalf("%s: unexpected result %q, %v", lang, res.Text, res.Error)
			}
		case <-time.After(45 * time.Second):
			t.Fatalf("%s: timeout waiting for ASR", lang)
		}
	}
}
