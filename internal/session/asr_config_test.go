package session

import (
	"testing"

	"github.com/Ostrovsky42/speak2type/internal/asr"
)

func TestASRProviderStaysFixedUntilIdle(t *testing.T) {
	// Construction and reconfiguration of cloud providers don't issue requests.
	cfg := asr.ASRConfig{Provider: asr.ProviderGroq, APIKey: "unused", SampleRate: 16000}
	svc, err := asr.NewASRService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Stop()
	o := NewOrchestrator(Config{}, Dependencies{ASR: svc})
	next := cfg
	next.Provider = asr.ProviderOpenAI
	for _, state := range []State{StateListening, StateProcessing, StateIdle} {
		o.state = state
		if state == StateIdle {
			o.outstanding = []uint64{1}
		}
		if err := o.ConfigureASR(next); err == nil || o.GetIPCState().Provider != cfg.Provider {
			t.Fatalf("provider changed while busy in %s", state)
		}
	}
	o.outstanding = nil
	if err := o.ConfigureASR(next); err != nil || o.GetIPCState().Provider != next.Provider {
		t.Fatalf("idle switch failed: %v", err)
	}
	next.Provider = "unknown"
	if err := o.ConfigureASR(next); err == nil || o.GetIPCState().Provider != asr.ProviderOpenAI {
		t.Fatal("failed switch must preserve active provider")
	}
}
