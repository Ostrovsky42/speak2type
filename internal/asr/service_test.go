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

		s.Start()
		s.Start()
		window := AudioWindow{Samples: []float32{1}}
		for i := 0; i < cap(s.jobs)+2; i++ {
			dropped, err := s.Submit(window)
			if err != nil || dropped != max(0, i-cap(s.jobs)) {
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
