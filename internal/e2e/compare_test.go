//go:build tinyasr && cgo

package e2e

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/asr"
	"github.com/Ostrovsky42/speak2type/internal/audio"
	"github.com/Ostrovsky42/speak2type/pkg/config"
)

// TestCompareASR compares only these three recordings. Repeated decodes
// measure latency, without adding repetitions to the WER denominator.
func TestCompareASR(t *testing.T) {
	dir := os.Getenv("SPEAK2TYPE_TEST_SPEECH")
	if !asr.WhisperEnabled || dir == "" {
		t.Skip("run make WITH_WHISPER=1 compare-asr with both local models")
	}
	t.Chdir(findProjectRoot())
	runs := 20
	if raw := os.Getenv("SPEAK2TYPE_COMPARE_RUNS"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			t.Fatalf("SPEAK2TYPE_COMPARE_RUNS must be a positive integer, got %q", raw)
		}
		runs = n
	}

	// References come from the same revisions as Makefile's SHA-checked WAVs.
	clips := []struct{ file, lang, reference string }{
		// ggml-org/whisper.cpp@19ceec8eac98 README.md, jfk.wav timestamp example.
		{"jfk.wav", "en", "And so my fellow Americans, ask not what your country can do for you, ask what you can do for your country."},
		// mozilla/DeepSpeech@6913ae817bc0 data/smoke_test/russian_sample_data/ru.csv.
		{"ru.wav", "ru", "бедняга ребят на его месте должен был быть я"},
		// ShkarupyloMaksym/GMST@0a5ff5906797 tests/fixtures/README.md, Common Voice 10.
		{"uk.wav", "uk", "хто попікся окропом на воду дує"},
	}
	cfg := asr.DefaultConfig()
	t.Logf("ASR comparison: %s/%s %s CPUs=%d threads=%d sample_rate=%d, one clip per language, fixed language, no prompt",
		runtime.GOOS, runtime.GOARCH, runtime.Version(), runtime.NumCPU(), cfg.Threads, cfg.SampleRate)
	t.Logf("Timing: Submit to result after one warmup per model/clip, %d trials, nearest-rank p95 (max for n < 20). WER uses the first timed transcript per clip.", runs)
	for _, engine := range []struct{ provider, model string }{
		{asr.ProviderTinyASR, config.TinyASRModel},
		{asr.ProviderWhisper, config.WhisperModel},
	} {
		cfg.Provider, cfg.ModelPath = engine.provider, engine.model
		var combined asrMetrics
		for _, clip := range clips {
			samples, err := audio.ReadWavFile(filepath.Join(dir, clip.file))
			if err != nil {
				t.Fatalf("%s: %v", clip.file, err)
			}
			cfg.LanguageMode = clip.lang
			m := measureASR(t, cfg, samples, clip.reference, runs)
			logASRMetrics(t, cfg, clip.lang, clip.file, m)
			combined.add(m)
		}
		logASRMetrics(t, cfg, "all", "pooled", combined)
	}
}

func measureASR(t *testing.T, cfg asr.ASRConfig, samples []float32, reference string, runs int) asrMetrics {
	t.Helper()
	svc, err := asr.NewASRService(cfg)
	if err != nil {
		t.Fatalf("%s/%s: %v", cfg.Provider, cfg.LanguageMode, err)
	}
	svc.Start()
	defer svc.Stop()

	ref := asrWords(reference)
	m := asrMetrics{samples: len(samples), words: len(ref)}
	var first []string
	for i := 0; i <= runs; i++ {
		start := time.Now()
		if dropped, err := svc.Submit(asr.AudioWindow{Samples: samples}); dropped != 0 || err != nil {
			t.Fatalf("%s/%s trial %d: dropped=%d err=%v", cfg.Provider, cfg.LanguageMode, i, dropped, err)
		}
		select {
		case result, ok := <-svc.Results():
			elapsed := time.Since(start)
			if !ok || result.Error != nil {
				t.Fatalf("%s/%s trial %d: result received=%t err=%v", cfg.Provider, cfg.LanguageMode, i, ok, result.Error)
			}
			if i == 0 {
				continue // warmup
			}
			m.latencies = append(m.latencies, elapsed)
			words := asrWords(result.Text)
			if i == 1 {
				first = words
				m.edits = wordDistance(ref, words)
			} else if !slices.Equal(first, words) {
				m.changed++
			}
		case <-time.After(45 * time.Second):
			t.Fatalf("%s/%s trial %d: timeout waiting for ASR", cfg.Provider, cfg.LanguageMode, i)
		}
	}
	return m
}

func logASRMetrics(t *testing.T, cfg asr.ASRConfig, language, file string, m asrMetrics) {
	t.Helper()
	t.Logf("ASR_COMPARE provider=%s model=%s lang=%s clip=%s audio_s=%.3f edits=%d ref_words=%d wer_pct=%.2f n=%d p95_ms=%.3f changed_runs=%d",
		cfg.Provider, cfg.ModelPath, language, file, float64(m.samples)/float64(cfg.SampleRate),
		m.edits, m.words, m.werPercent(), len(m.latencies), float64(m.p95())/float64(time.Millisecond), m.changed)
}
