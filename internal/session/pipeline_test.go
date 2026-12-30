package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/asr"
	"github.com/Ostrovsky42/speak2type/internal/event"
	"github.com/Ostrovsky42/speak2type/internal/vad"
)

// The source, recognizer and editor are controlled by the test. All queues,
// segmentation, state transitions and event publishing are production code.
// Within a synctest bubble Wait establishes that the workers have parked.
type testMic struct {
	pcm  []float32
	lost uint64
}

func (m *testMic) Start() error               { return nil }
func (m *testMic) Stop() error                { return nil }
func (m *testMic) OverwrittenSamples() uint64 { return m.lost }
func (m *testMic) Available() int             { return len(m.pcm) }
func (m *testMic) Read(dst []float32) int {
	n := copy(dst, m.pcm)
	m.pcm = m.pcm[n:]
	return n
}
func (m *testMic) Drain() []float32 {
	tail := m.pcm
	m.pcm = nil
	return tail
}

type testDetector struct{}

func (testDetector) ResetState() error { return nil }
func (testDetector) Process(pcm []float32) (float32, error) {
	if pcm[0] < 0 {
		return 0, errors.New("detector failed")
	}
	return pcm[0], nil
}

type testRecognizer struct {
	windows []asr.AudioWindow
	results chan asr.TranscriptionChunk
	manual  bool
	reject  bool
}

func (*testRecognizer) Config() asr.ASRConfig            { return asr.DefaultConfig() }
func (*testRecognizer) Reconfigure(asr.ASRConfig) error  { return nil }
func (*testRecognizer) SetLanguageMode(string) error     { return nil }
func (r *testRecognizer) Results() <-chan asr.TranscriptionChunk {
	return r.results
}
func (r *testRecognizer) SubmitTracked(w asr.AudioWindow) (*asr.AudioWindow, error) {
	if r.reject {
		return nil, errors.New("rejected")
	}
	r.windows = append(r.windows, w)
	if !r.manual {
		r.results <- asr.TranscriptionChunk{
			SessionID: w.SessionID, WindowID: w.WindowID,
			Text: fmt.Sprintf("%d/%d", w.SessionID, w.WindowID),
		}
	}
	return nil, nil
}

type testEditor struct {
	hold   chan struct{}
	texts  []string
	failAt int
}

func (*testEditor) CaptureTargetWindow() string { return "editor" }
func (*testEditor) FocusTargetWindow() error    { return nil }
func (*testEditor) IsTargetWindowActive() bool  { return true }
func (e *testEditor) PasteContext(ctx context.Context, s string, _ bool) error {
	e.texts = append(e.texts, s)
	if e.hold != nil {
		select {
		case <-e.hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if len(e.texts) == e.failAt {
		return errors.New("clipboard busy")
	}
	return nil
}

type pipeline struct {
	*Orchestrator
	mic    *testMic
	asr    *testRecognizer
	editor *testEditor
	bus    *event.Bus
}

func newPipeline() *pipeline {
	p := &pipeline{
		mic:    &testMic{},
		asr:    &testRecognizer{results: make(chan asr.TranscriptionChunk, 32)},
		editor: &testEditor{},
		bus:    event.NewBus(),
	}
	p.Orchestrator = NewOrchestrator(Config{}, Dependencies{
		Audio: p.mic, VAD: testDetector{}, ASR: p.asr, Input: p.editor,
	})
	p.SetEventBus(p.bus)
	p.Start()
	return p
}

func (p *pipeline) begin(t *testing.T) {
	t.Helper()
	if err := p.StartSession(ModeContinuous); err != nil {
		t.Fatal(err)
	}
}

// Fake time alone does not synchronize the producer with ticker reads.
func (p *pipeline) feed(pcm []float32) {
	p.mu.Lock()
	p.mic.pcm = append(p.mic.pcm, pcm...)
	p.mu.Unlock()
}

func (p *pipeline) blockPaste() func() {
	ch := make(chan struct{})
	p.editor.hold = ch
	return func() { close(ch) }
}

// Twelve 32 ms speech frames, followed by exactly enough silence to end.
func phrase() []float32 {
	pcm := make([]float32, 28*512)
	for i := range 12 * 512 {
		pcm[i] = 1
	}
	return pcm
}

func TestPipelineOneHundredSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPipeline()
		defer p.Stop()
		events, cancel := p.bus.Subscribe("audit", 32)
		defer cancel()
		// Do not read the console channel. Its finite buffer will fill.
		for n := uint64(1); n <= 100; n++ {
			p.begin(t)
			p.feed(phrase())
			if n%2 == 0 {
				time.Sleep(time.Second)
				synctest.Wait()
				if p.mic.Available() != 0 || len(p.editor.texts) != int(n) {
					t.Fatalf("session %d did not commit its first window live", n)
				}
			}
			p.StopSession()
			synctest.Wait()
			status := p.GetIPCState()
			if status.State != "idle" || status.SessionID != n || status.WindowCount != 1 ||
				status.FinishedWindows != 1 || status.FailedWindows != 0 ||
				status.PendingASR != 0 || status.PendingInput != 0 || status.LastError != "" {
				t.Fatalf("session %d: %+v", n, status)
			}
			if len(p.editor.texts) != int(n) || p.editor.texts[n-1] != fmt.Sprintf("%d/1 ", n) {
				t.Fatalf("wrong output in session %d: %v", n, p.editor.texts)
			}
			if n > 1 && !slices.Equal(p.asr.windows[n-1].Samples, p.asr.windows[0].Samples) {
				t.Fatalf("burst and paced segmentation diverged on session %d", n)
			}
			done, finished := 0, 0
			for len(events) > 0 {
				e := <-events
				if e.SessionID != n {
					t.Fatalf("stale session: %+v", e)
				}
				switch e.Type {
				case event.TypeDone:
					done++
				case event.TypeWindowFinished:
					if e.WindowID != 1 || e.Outcome != "input_complete" {
						t.Fatalf("window: %+v", e)
					}
					finished++
				case event.TypeError, event.TypeSessionFailed:
					t.Fatalf("unexpected failure: %+v", e)
				}
			}
			if done != 1 || finished != 1 {
				t.Fatalf("session %d: done=%d finished=%d", n, done, finished)
			}
		}
		t.Log("100 recordings, 100 ordered commits, zero duplicates or unfinished windows")
	})
}

func TestBlockedPasteDoesNotBlockCaptureOrAllowRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPipeline()
		defer p.Stop()
		release := p.blockPaste()
		defer func() {
			if release != nil {
				release()
			}
		}()
		p.begin(t)
		for n := 1; n <= 3; n++ {
			synctest.Wait()
			p.feed(phrase())
			time.Sleep(time.Second)
			synctest.Wait()
			state := p.GetIPCState()
			if p.mic.Available() != 0 || state.PendingASR != 0 || state.PendingInput != n || len(p.editor.texts) != 1 {
				t.Fatalf("capture or FIFO stalled at phrase %d: %+v", n, state)
			}
		}
		p.StopSession()
		if s := p.GetIPCState(); s.State != "processing" || p.bus.Snapshot().State != event.StateInjecting {
			t.Fatalf("premature finalization: %+v", s)
		}
		if p.StartSession(ModeContinuous) == nil || p.SetProfile(ProfileCommands) == nil || p.ConfigureASR(asr.DefaultConfig()) == nil {
			t.Fatal("new session or reconfiguration accepted before last paste")
		}
		release()
		release = nil
		synctest.Wait()
		if !slices.Equal(p.editor.texts, []string{"1/1 ", "1/2 ", "1/3 "}) ||
			p.GetIPCState().State != "idle" || p.bus.Snapshot().State != event.StateDone {
			t.Fatalf("incorrect final state %+v or FIFO %v", p.GetIPCState(), p.editor.texts)
		}
	})
}

func TestStaleAndRepeatedResultsCannotConsumePendingWindows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPipeline()
		defer p.Stop()
		p.asr.manual = true
		for id := uint64(1); id <= 2; id++ {
			p.begin(t)
			p.feed(append(phrase(), phrase()...))
			p.StopSession()
			for _, old := range []uint64{id - 1, id + 1} {
				p.asr.results <- asr.TranscriptionChunk{SessionID: old, WindowID: 1, Text: "wrong session"}
			}
			first := asr.TranscriptionChunk{SessionID: id, WindowID: 1, Text: "Да."}
			p.asr.results <- first
			p.asr.results <- first
			synctest.Wait()
			if s := p.GetIPCState(); s.PendingASR != 1 || s.FinishedWindows != 1 || s.State != "processing" {
				t.Fatalf("duplicate retired a pending window: %+v", s)
			}
			p.asr.results <- asr.TranscriptionChunk{SessionID: id, WindowID: 2, Text: "Да."}
			synctest.Wait()
			if s := p.GetIPCState(); s.State != "idle" || s.FinishedWindows != 2 || s.FailedWindows != 0 {
				t.Fatalf("unexpected completion: %+v", s)
			}
		}
		if !slices.Equal(p.editor.texts, []string{"Да. ", "Да. ", "Да. ", "Да. "}) {
			t.Fatalf("stale result or collapsed repetition: %v", p.editor.texts)
		}
	})
}

func TestTranscriptionInjectionFlow(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		prepare    func(*pipeline)
	}{
		{"successful final paste", "", func(*pipeline) {}},
		{"paste failure", "inject_failed", func(p *pipeline) { p.editor.failAt = 1 }},
		{"detector failure", "vad_error", func(p *pipeline) { p.mic.pcm[0] = -1 }},
		{"capture overflow", "audio_overflow", func(p *pipeline) { p.mic.lost = 7 }},
		{"admission failure", "asr_submit_failed", func(p *pipeline) { p.asr.reject = true }},
		{"recognition failure", "asr_error", func(p *pipeline) { p.asr.manual = true }},
		{"closed result stream", "asr_results_closed", func(p *pipeline) { p.asr.manual = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPipeline()
				defer p.Stop()
				p.begin(t)
				p.feed(phrase())
				p.mu.Lock()
				tc.prepare(p)
				p.mu.Unlock()
				p.StopSession()
				switch tc.code {
				case "asr_results_closed":
					close(p.asr.results)
				case "asr_error":
					p.asr.results <- asr.TranscriptionChunk{SessionID: 1, WindowID: 1, Error: errors.New("decoder failed")}
				}
				synctest.Wait()
				want := event.StateError
				if tc.code == "" {
					want = event.StateDone
				}
				state := p.GetIPCState()
				if state.State != "idle" || state.LastError != tc.code || state.WindowCount != 1 ||
					state.FinishedWindows != 1 || p.bus.Snapshot().State != want {
					t.Fatalf("state %+v, outcome %s, want %s", state, p.bus.Snapshot().State, want)
				}
			})
		})
	}
}

func TestInputQueueOverloadAndShutdown(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			p := newPipeline()
			defer p.Stop()
			release := p.blockPaste()
			p.begin(t)
			n := maxPendingInput + 1
			if shutdown {
				n = 3
			}
			for range n {
				// Overload while the microphone is still live. Stopped
				// recordings instead wait for both queues to make room.
				p.feed(phrase())
				time.Sleep(time.Second)
				synctest.Wait()
			}
			p.StopSession()
			synctest.Wait()
			s := p.GetIPCState()
			if s.PendingInput != min(n, maxPendingInput) || len(p.editor.texts) != 1 {
				t.Fatalf("incorrect queue bound: %+v", s)
			}
			if shutdown {
				p.Stop()
				if len(p.editor.texts) != 1 || p.StartSession(ModeContinuous) == nil {
					t.Fatal("shutdown allowed additional input or restart")
				}
			} else {
				release()
				synctest.Wait()
				if len(p.editor.texts) != maxPendingInput || s.LastError != "input_overflow" {
					t.Fatalf("admitted input lost or overflow hidden: %+v", s)
				}
			}
			s = p.GetIPCState()
			if s.FinishedWindows != uint64(n) || s.PendingInput != 0 || s.State != "idle" ||
				s.FailedWindows == 0 || p.bus.Snapshot().State != event.StateError {
				t.Fatalf("incorrect terminal state: %+v", s)
			}
		})
	}
}

func TestLivePasteFailureSuspendsFurtherInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPipeline()
		defer p.Stop()
		p.editor.failAt = 1
		p.begin(t)
		p.feed(phrase())
		time.Sleep(time.Second)
		synctest.Wait()
		if s := p.GetIPCState(); s.State != "listening" || s.LastError != "inject_failed" {
			t.Fatalf("missing live failure: %+v", s)
		}
		p.feed(phrase())
		p.StopSession()
		synctest.Wait()
		if s := p.GetIPCState(); s.FailedWindows != 2 || s.State != "idle" ||
			p.bus.Snapshot().State != event.StateError || len(p.editor.texts) != 1 {
			t.Fatalf("unexpected retry or false success: %+v", s)
		}
		p.begin(t)
		p.feed(phrase())
		p.StopSession()
		synctest.Wait()
		if len(p.editor.texts) != 2 || p.bus.Snapshot().State != event.StateDone {
			t.Fatal("new session did not reset the input failure")
		}
	})
}

func TestProfileRoundTripRestoresStartupThresholds(t *testing.T) {
	cfg := vad.DefaultGateConfig()
	cfg.MinSilenceDuration = 731 * time.Millisecond
	gate := vad.NewGate(cfg)
	o := NewOrchestrator(Config{}, Dependencies{Gate: gate})
	defer o.Stop()
	if err := o.SetProfile(ProfileCommands); err != nil || gate.Config() == cfg {
		t.Fatalf("commands profile: %v", err)
	}
	if err := o.SetProfile(ProfileDictation); err != nil || gate.Config() != cfg {
		t.Fatalf("changed startup thresholds: %+v (%v)", gate.Config(), err)
	}
	if err := o.SetProfile("invalid"); err == nil || gate.Config() != cfg {
		t.Fatal("accepted an invalid profile")
	}
}

func TestStopDrainsBurstWithoutEvictions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPipeline()
		defer p.Stop()
		p.asr.manual = true
		release := p.blockPaste()
		p.begin(t)
		const count = maxPendingInput + 2
		for range count {
			p.feed(phrase())
		}
		p.StopSession()
		synctest.Wait()
		if got := len(p.asr.windows); got != asr.QueueCapacity {
			t.Fatalf("blocked recognizer received %d windows at stop", got)
		}
		for id := 1; id <= count; id++ {
			if len(p.asr.windows) < id {
				t.Fatalf("tail stopped advancing before window %d", id)
			}
			p.asr.results <- asr.TranscriptionChunk{
				SessionID: 1, WindowID: uint64(id), Text: fmt.Sprintf("word%d", id),
			}
			synctest.Wait()
			state := p.GetIPCState()
			if state.PendingASR > asr.QueueCapacity || state.PendingASR+state.PendingInput > maxPendingInput {
				t.Fatalf("burst exceeded capacity: %+v", state)
			}
			if id == maxPendingInput {
				if state.PendingInput != maxPendingInput || state.State != "processing" ||
					len(p.asr.windows) != maxPendingInput {
					t.Fatalf("tail ignored stalled editor: %+v", state)
				}
				release()
				synctest.Wait()
			}
		}
		s := p.GetIPCState()
		if s.State != "idle" || s.FinishedWindows != count || s.FailedWindows != 0 ||
			s.LastError != "" || len(p.editor.texts) != count {
			t.Fatalf("lost or duplicated window after stop: %+v", s)
		}
		for i, text := range p.editor.texts {
			if text != fmt.Sprintf("word%d ", i+1) {
				t.Fatalf("paste %d out of order: %q", i, text)
			}
		}
	})
}
