//go:build tinyasr && cgo

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/asr"
	"github.com/Ostrovsky42/speak2type/internal/audio"
)

// The pinned speech fixtures are fetched by make test-speech and in CI.
// They stay out of the repository and distribution.
func TestTinyASRSpeech(t *testing.T) {
	t.Chdir(findProjectRoot())
	path := os.Getenv("SPEAK2TYPE_TEST_SPEECH")
	if path == "" {
		t.Skip("run make test-speech to include the speech fixtures")
	}
	svc, err := asr.NewASRService(asr.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	svc.Start()
	defer svc.Stop()
	for _, tc := range []struct {
		file, language, word1, word2 string
	}{
		{"jfk.wav", "en", "country", "fellow"},
		{"ru.wav", "ru", "месте", "должен"},
		{"uk.wav", "uk", "воду", "хто"},
	} {
		samples, err := audio.ReadWavFile(filepath.Join(path, tc.file))
		if err != nil {
			t.Fatal(err)
		}
		for _, lang := range []string{tc.language, "auto"} {
			if err := svc.SetLanguageMode(lang); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if dropped, err := svc.Submit(asr.AudioWindow{Samples: samples}); dropped != 0 || err != nil {
				t.Fatalf("submit: dropped=%d err=%v", dropped, err)
			}
			select {
			case res := <-svc.Results():
				t.Logf("%s/%s: %.2fs of speech in %v", tc.file, lang, res.EndSec, time.Since(start))
				transcript := strings.ToLower(res.Text)
				if res.Error != nil || !strings.Contains(transcript, tc.word1) || !strings.Contains(transcript, tc.word2) {
					t.Errorf("%s/%s: unexpected result %q, %v", tc.file, lang, res.Text, res.Error)
				}
			case <-time.After(45 * time.Second):
				t.Fatalf("%s: timeout waiting for ASR", lang)
			}
		}
	}
}
