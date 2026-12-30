package e2e

import (
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Ostrovsky42/speak2type/internal/audio"
	"github.com/Ostrovsky42/speak2type/internal/vad"
)

func findProjectRoot() string {
	cwd, _ := os.Getwd()
	dir := cwd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return cwd
}

func TestE2E_VAD_Regression(t *testing.T) {
	// Root detection for libs/models
	projectRoot := findProjectRoot()
	libName := "libonnxruntime.so"
	if runtime.GOOS == "darwin" {
		libName = "libonnxruntime.dylib"
	}
	libPath := filepath.Join(projectRoot, "third_party/lib", libName)
	modelPath := filepath.Join(projectRoot, "models/silero_vad.onnx")

	t.Logf("Project Root: %s", projectRoot)
	if _, err := os.Stat(libPath); os.IsNotExist(err) {
		t.Skipf("libonnxruntime missing at %s, skipping e2e", libPath)
	}
	if _, err := os.Stat(modelPath); os.IsNotExist(err) {
		t.Skipf("VAD model missing at %s, skipping e2e", modelPath)
	}

	config := vad.DefaultConfig()
	config.LibPath = libPath
	config.ModelPath = modelPath

	v, err := vad.NewVADService(config)
	if err != nil {
		t.Fatalf("Failed to init VAD: %v", err)
	}
	defer v.Close()

	// Pinned speech fixtures are available in CI. Generate the negative
	// controls in memory so a fresh checkout exercises VAD without extra WAVs.
	tone := make([]float32, config.SampleRate*2)
	noise := make([]float32, len(tone))
	rng := rand.New(rand.NewPCG(42, 17))
	for i := range tone {
		tone[i] = 0.1 * float32(math.Sin(2*math.Pi*1000*float64(i)/float64(config.SampleRate)))
		noise[i] = 0.1 * (2*rng.Float32() - 1)
	}
	check := func(t *testing.T, samples []float32, wantSpeech bool) {
		t.Helper()
		if err := v.ResetState(); err != nil {
			t.Fatal(err)
		}
		// Check acoustic classification separately from the configured speech and silence durations.
		gate := vad.NewGate(vad.GateConfig{ThresholdStart: 0.5, ThresholdEnd: 0.35})
		detected := false
		var peak float32
		for len(samples) >= config.ChunkSize {
			prob, err := v.Process(samples[:config.ChunkSize])
			if err != nil {
				t.Fatal(err)
			}
			if !(prob >= 0 && prob <= 1) {
				t.Fatalf("invalid probability %g", prob)
			}
			peak = max(peak, prob)
			_, active := gate.Process(prob)
			detected = detected || active
			samples = samples[config.ChunkSize:]
		}
		if detected != wantSpeech {
			t.Errorf("speech = %v, want %v (peak %g)", detected, wantSpeech, peak)
		}
	}
	t.Run("tone", func(t *testing.T) { check(t, tone, false) })
	t.Run("noise", func(t *testing.T) { check(t, noise, false) })
	if dir := os.Getenv("SPEAK2TYPE_TEST_SPEECH"); dir != "" {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(projectRoot, dir)
		}
		for _, name := range []string{"ru.wav", "uk.wav", "jfk.wav"} {
			t.Run(name, func(t *testing.T) {
				samples, err := audio.ReadWavFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				check(t, samples, true)
			})
		}
	}
}
