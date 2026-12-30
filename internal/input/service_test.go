package input

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestDryRunDoesNotRequireOrActivateADesktop(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("XDG_SESSION_TYPE", "")
	injector, err := NewKeyboardInjector(Config{Enabled: true, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if name := injector.CaptureTargetWindow(); name != "" || injector.targetWindow != nil {
		t.Fatal("dry-run must not capture a desktop window")
	}
	if err := injector.FocusTargetWindow(); err != nil || !injector.IsTargetWindowActive() {
		t.Fatalf("unexpected focus guard during dry-run: %v", err)
	}
	if err := injector.Paste("test", true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := injector.PasteContext(ctx, "test", true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled dry run: %v", err)
	}
}

func TestPasteSafety(t *testing.T) {
	failed := errors.New("desktop operation failed")
	for _, tc := range []struct {
		name, wantKeys, wantClipboard string
		wantErr                       bool
	}{
		{"success", "DVU", "original", false},
		{"write failure", "", "original", true},
		{"focus during settle", "", "original", true},
		{"copy during settle", "", "new", true},
		{"copy after paste", "DVU", "new", false},
		{"focus after modifier", "DU", "original", true},
		{"guard disabled", "DVU", "original", false},
		{"down failure", "DU", "original", true},
		{"tap failure", "DVU", "original", true},
		{"up failure", "DVU", "original", true},
		{"restore disabled", "DVU", "dictation", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{
				SettleDelay:       time.Millisecond,
				PasteDelay:        2 * time.Millisecond,
				DisableFocusGuard: tc.name == "guard disabled",
			}
			keys, clipboard, active := "", "original", true
			key := func(event, failure string) func(string) error {
				return func(string) error {
					keys += event
					if tc.name == failure {
						return failed
					}
					return nil
				}
			}
			ops := pasteOps{
				read: func() (string, error) { return clipboard, nil },
				write: func(text string) error {
					if tc.name == "write failure" {
						return failed
					}
					clipboard = text
					return nil
				},
				active: func() bool { return active },
				down:   key("D", "down failure"),
				tap:    key("V", "tap failure"),
				up:     key("U", "up failure"),
				sleep: func(_ context.Context, delay time.Duration) {
					switch {
					case delay == cfg.SettleDelay && (tc.name == "focus during settle" || cfg.DisableFocusGuard):
						active = false
					case delay == cfg.SettleDelay && tc.name == "copy during settle":
						clipboard = "new"
					case delay == cfg.PasteDelay && tc.name == "copy after paste":
						clipboard = "new"
					case keys == "D" && tc.name == "focus after modifier":
						active = false
					}
				},
			}
			err := ops.paste(t.Context(), cfg, "dictation", tc.name != "restore disabled")
			if (err != nil) != tc.wantErr || keys != tc.wantKeys || clipboard != tc.wantClipboard {
				t.Fatalf("keys=%q clipboard=%q err=%v", keys, clipboard, err)
			}
		})
	}
}

func TestCancelPasteBeforeShortcut(t *testing.T) {
	for _, tc := range []struct {
		name     string
		focus    time.Duration
		cancelAt time.Duration
		newCopy  bool
		wantKeys string
	}{
		{"focus delay", time.Hour, 0, false, ""},
		{"settle delay", 0, 0, false, ""},
		{"new clipboard during settle", 0, 0, true, ""},
		{"modifier held", 0, 2 * time.Millisecond, false, "DU"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				keys, clipboard := "", "original"
				ops := pasteOps{
					read:   func() (string, error) { return clipboard, nil },
					write:  func(s string) error { clipboard = s; return nil },
					active: func() bool { return true },
					down:   func(string) error { keys += "D"; return nil },
					tap:    func(string) error { keys += "V"; return nil },
					up:     func(string) error { keys += "U"; return nil },
					sleep:  pasteDelay,
				}
				cfg := Config{FocusDelay: tc.focus, SettleDelay: time.Millisecond}
				done := make(chan error, 1)
				go func() { done <- ops.paste(ctx, cfg, "dictation", true) }()
				time.Sleep(tc.cancelAt)
				synctest.Wait()
				wantClipboard := "original"
				if tc.newCopy {
					clipboard, wantClipboard = "new", "new"
				}
				now := time.Now()
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("paste: %v", err)
				}
				if elapsed := time.Since(now); elapsed != 0 || keys != tc.wantKeys || clipboard != wantClipboard {
					t.Fatalf("cancel took %v, keys=%q clipboard=%q", elapsed, keys, clipboard)
				}
			})
		})
	}
}
