package cli

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/audio"
	"github.com/Ostrovsky42/speak2type/internal/event"
	"github.com/Ostrovsky42/speak2type/internal/ipc"
	"github.com/Ostrovsky42/speak2type/internal/session"
	"github.com/Ostrovsky42/speak2type/internal/vad"
	"github.com/Ostrovsky42/speak2type/pkg/config"
)

func TestCaptureStatsIPCFields(t *testing.T) {
	// A ready daemon must distinguish a silent device from an older build
	// lacking the command, even when all four counters are zero.
	for _, tc := range []struct {
		stats audio.CaptureStats
		want  string
	}{
		{audio.CaptureStats{}, `{"frames":0,"callbacks":0,"lost_samples":0,"unread_samples":0}`},
		{audio.CaptureStats{Frames: 960, Callbacks: 2, LostSamples: 5, UnreadSamples: 443},
			`{"frames":960,"callbacks":2,"lost_samples":5,"unread_samples":443}`},
	} {
		got, err := json.Marshal(tc.stats)
		if err != nil || string(got) != tc.want {
			t.Fatalf("capture_stats = %s, err=%v, want %s", got, err, tc.want)
		}
	}
}

func TestStartupGateConfig(t *testing.T) {
	cfg := config.Default()
	got, err := startupGateConfig(cfg.VAD)
	if err != nil || got != vad.DefaultGateConfig() || got.MinSilenceDuration != 500*time.Millisecond {
		t.Fatalf("default gate = %+v, err=%v", got, err)
	}

	// Loading JSON over defaults must preserve explicit zeros.
	if err := json.Unmarshal([]byte(`{"vad":{"threshold":0.1,"min_speech_duration_ms":0,"min_silence_duration_ms":0}}`), cfg); err != nil {
		t.Fatal(err)
	}
	got, err = startupGateConfig(cfg.VAD)
	if err != nil || got.ThresholdStart != 0.1 || got.ThresholdEnd != 0.05 || got.MinSpeechDuration != 0 || got.MinSilenceDuration != 0 {
		t.Fatalf("immediate gate = %+v, err=%v", got, err)
	}

	cfg.VAD.Threshold = 1
	cfg.VAD.MinSpeechDurationMS = 125
	cfg.VAD.MinSilenceDurationMS = 7000
	got, err = startupGateConfig(cfg.VAD)
	if err != nil || got.ThresholdStart != 1 || got.MinSpeechDuration != 125*time.Millisecond || got.MinSilenceDuration != 7*time.Second {
		t.Fatalf("custom gate = %+v, err=%v", got, err)
	}
}

func TestStartupGateConfigRejectsInvalidSettings(t *testing.T) {
	for _, tc := range []struct {
		field string
		cfg   config.VADConfig
	}{
		{"enabled", config.VADConfig{Enabled: false, Threshold: 0.5}},
		{"threshold", config.VADConfig{Enabled: true, Threshold: 0}},
		{"threshold", config.VADConfig{Enabled: true, Threshold: 1.01}},
		{"threshold", config.VADConfig{Enabled: true, Threshold: float32(math.NaN())}},
		{"min_speech_duration_ms", config.VADConfig{Enabled: true, Threshold: 0.5, MinSpeechDurationMS: -1}},
		{"min_speech_duration_ms", config.VADConfig{Enabled: true, Threshold: 0.5, MinSpeechDurationMS: 7001}},
		{"min_silence_duration_ms", config.VADConfig{Enabled: true, Threshold: 0.5, MinSilenceDurationMS: -1}},
		{"min_silence_duration_ms", config.VADConfig{Enabled: true, Threshold: 0.5, MinSilenceDurationMS: 7001}},
	} {
		if _, err := startupGateConfig(tc.cfg); err == nil || !strings.Contains(err.Error(), "vad."+tc.field) {
			t.Errorf("invalid %+v: %v", tc.cfg, err)
		}
	}
}

func TestSetSessionProfile(t *testing.T) {
	blocked := errors.New("recording in progress")
	var calls int
	set := func(profile session.ProfileType) error {
		calls++
		if profile != session.ProfileCommands {
			t.Fatalf("unexpected profile %q", profile)
		}
		return blocked
	}
	for _, raw := range []string{`{`, `null`, `{}`, `{"profile":" "}`, `{"profile":42}`} {
		if err := setSessionProfile(json.RawMessage(raw), set); err == nil || calls != 0 {
			t.Fatalf("invalid profile accepted: %s", raw)
		}
	}
	if err := setSessionProfile(json.RawMessage(`{"profile":"commands"}`), set); !errors.Is(err, blocked) || calls != 1 {
		t.Fatalf("profile update: err=%v calls=%d", err, calls)
	}
}

func TestProgressAndEventIdentifiers(t *testing.T) {
	state := ipc.StateInfo{SessionID: 9, WindowCount: 4, FinishedWindows: 3, PendingASR: 1, PendingInput: 2}
	if got := formatProgress(state); got != "session_id=9 windows=3/4 pending_asr=1 pending_input=2" {
		t.Fatalf("progress = %q", got)
	}
	got := formatEvent(event.Event{SessionID: 9, WindowID: 3, Outcome: "partial"})
	empty := formatEvent(event.Event{})
	for _, field := range []string{"session_id=9", "window_id=3", "outcome=partial"} {
		name, _, _ := strings.Cut(field, "=")
		if !strings.Contains(got, field) || strings.Contains(empty, name+"=") {
			t.Fatalf("unexpected event fields: %q / %q", got, empty)
		}
	}
}
