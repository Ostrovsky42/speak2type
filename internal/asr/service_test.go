package asr

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

type lifecycleProvider struct {
	block  bool
	err    error
	calls  int
	closes int
}

func (p *lifecycleProvider) Transcribe(ctx context.Context, _ []float32) (string, error) {
	p.calls++
	if p.block {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return "text", p.err
}

func (p *lifecycleProvider) Close() error {
	p.closes++
	return nil
}

func TestStopWithFullResults(t *testing.T) {
	for _, resultErr := range []error{nil, errors.New("transcription failed")} {
		synctest.Test(t, func(t *testing.T) {
			p := &lifecycleProvider{err: resultErr}
			s := newService(DefaultConfig(), p)
			s.Start()
			for i := 0; i <= cap(s.results); i++ {
				if dropped, err := s.Submit(AudioWindow{Samples: []float32{1}}); err != nil || dropped != 0 {
					t.Fatalf("submit %d: dropped=%d, err=%v", i, dropped, err)
				}
				synctest.Wait()
			}
			if len(s.results) != cap(s.results) || p.calls != cap(s.results)+1 {
				t.Fatal("expected worker blocked on the extra result")
			}
			s.Stop()
			for result := range s.Results() {
				if !errors.Is(result.Error, resultErr) {
					t.Fatalf("unexpected completion error: %v", result.Error)
				}
			}
			if p.closes != 1 {
				t.Fatalf("close count = %d", p.closes)
			}
		})
	}
}

func TestServiceLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &lifecycleProvider{block: true}
		s := newService(DefaultConfig(), p)
		if _, err := s.Submit(AudioWindow{}); err == nil {
			t.Fatal("accepted empty job without a matching completion")
		}

		capacity := cap(s.jobs)
		s.Start()
		s.Start()
		window := AudioWindow{Samples: []float32{1}}
		for i := 0; i < capacity+2; i++ {
			dropped, err := s.Submit(window)
			if err != nil || dropped != max(0, i-capacity) {
				t.Fatalf("submit %d: dropped=%d, err=%v", i, dropped, err)
			}
			synctest.Wait()
		}
		if p.calls != 1 {
			t.Fatalf("expected one blocked inference, got %d", p.calls)
		}

		go s.Stop()
		s.Stop()
		s.Start()
		synctest.Wait()
		if p.closes != 1 || p.calls != 1 {
			t.Fatalf("calls=%d, closes=%d", p.calls, p.closes)
		}
		if _, err := s.Submit(window); !errors.Is(err, context.Canceled) {
			t.Fatalf("submit after stop: %v", err)
		}
		if err := s.Reconfigure(DefaultConfig()); !errors.Is(err, context.Canceled) {
			t.Fatalf("reload after stop: %v", err)
		}
		if err := s.SetLanguageMode("uk"); !errors.Is(err, context.Canceled) {
			t.Fatalf("language change after stop: %v", err)
		}
	})
}

func TestStopWhileReloading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		current, next := &lifecycleProvider{}, &lifecycleProvider{}
		s := newService(DefaultConfig(), current)
		release := make(chan struct{})
		reloaded := make(chan error, 1)
		go func() {
			reloaded <- s.reconfigure(DefaultConfig(), func(ASRConfig) (Provider, error) {
				<-release
				return next, nil
			})
		}()
		synctest.Wait()
		go s.Stop()
		synctest.Wait()
		close(release)
		if err := <-reloaded; !errors.Is(err, context.Canceled) {
			t.Fatalf("reload during shutdown: %v", err)
		}
		s.Stop()
		if current.closes != 1 || next.closes != 1 {
			t.Fatalf("close counts: current=%d, next=%d", current.closes, next.closes)
		}
	})
}

type trackedProvider struct {
	release chan struct{}
	err     error
}

func (p *trackedProvider) Transcribe(ctx context.Context, samples []float32) (string, error) {
	switch samples[0] {
	case 1:
		select {
		case <-p.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	case 3:
		return "", p.err
	case 4:
		return "", nil // Silence still completes a specific window.
	}
	return "text", nil
}

func TestSubmitTrackedEvictionAndCompletions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &trackedProvider{release: make(chan struct{}), err: errors.New("decode failure")}
		s := newService(DefaultConfig(), p)
		defer s.Stop()
		windows := []AudioWindow{
			{SessionID: 71, WindowID: 1, Samples: []float32{1}},
			{SessionID: 71, WindowID: 2, Samples: []float32{2}},
			{SessionID: 72, WindowID: 1, Samples: []float32{3}},
			{SessionID: 72, WindowID: 2, Samples: []float32{4}},
			{SessionID: 72, WindowID: 3, Samples: []float32{5}},
		}
		for i, window := range windows {
			if i == 3 {
				// The worker claims the first job from the full queue and
				// blocks in inference. The next submission must fit.
				s.Start()
				synctest.Wait()
			}
			evicted, err := s.SubmitTracked(window)
			if err != nil {
				t.Fatal(err)
			}
			if i < 4 {
				if evicted != nil {
					t.Fatalf("unexpected eviction on submission %d: %+v", i, evicted)
				}
			} else if evicted == nil || evicted.SessionID != 71 || evicted.WindowID != 2 || evicted.Samples[0] != 2 {
				t.Fatalf("wrong eviction: %+v", evicted)
			}
		}
		close(p.release)
		synctest.Wait()
		for _, i := range []int{0, 2, 3, 4} {
			got := <-s.Results()
			want := windows[i]
			if got.SessionID != want.SessionID || got.WindowID != want.WindowID {
				t.Fatalf("got %d/%d, want %d/%d", got.SessionID, got.WindowID, want.SessionID, want.WindowID)
			}
			if i == 2 {
				if !errors.Is(got.Error, p.err) {
					t.Fatalf("missing provider error: %v", got.Error)
				}
			} else if got.Error != nil || (got.Text == "") != (i == 3) {
				t.Fatalf("unexpected completion: %+v", got)
			}
		}
		if len(s.Results()) != 0 {
			t.Fatal("evicted window produced a completion")
		}
	})
}
