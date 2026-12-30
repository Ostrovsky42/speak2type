package input

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"reflect"
	"runtime"
	"sync"
	"time"

	"github.com/go-vgo/robotgo"
)

// KeyboardInjector handles keyboard input simulation & text injection.
type KeyboardInjector struct {
	mu           sync.Mutex
	enabled      bool
	isWayland    bool
	conf         Config
	targetWindow *targetWindow
}

type targetWindow struct {
	handle robotgo.Handle
	label  string
}

var ErrInjectionDisabled = errors.New("input injection disabled")

// Config for KeyboardInjector
type Config struct {
	TypingSpeed  time.Duration // Default: 10ms
	Enabled      bool          // Default: true
	ForceWayland bool          // Allow injection on Wayland despite risks
	DryRun       bool          // If true, only log actions, don't execute
	FocusDelay   time.Duration // Delay before paste (e.g. 100ms)
	SettleDelay  time.Duration // Delay after write before Ctrl+V (e.g. 100ms)
	PasteDelay   time.Duration // Delay after Ctrl+V before restore (e.g. 700ms)

	DisableFocusGuard bool
}

// NewKeyboardInjector creates a new input injector.
func NewKeyboardInjector(cfg Config) (*KeyboardInjector, error) {
	sessionType := os.Getenv("XDG_SESSION_TYPE")
	isWayland := sessionType == "wayland"

	if !cfg.DryRun && runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && !isWayland {
		return nil, fmt.Errorf("DISPLAY not set and not in Wayland: input injection impossible")
	}

	injector := &KeyboardInjector{
		enabled:   cfg.Enabled,
		isWayland: isWayland,
		conf:      cfg,
	}

	if isWayland && !cfg.ForceWayland {
		log.Println("⚠️  Wayland detected. Input injection DISABLED for safety.")
		injector.enabled = false
	} else if isWayland && cfg.ForceWayland {
		log.Println("⚠️  Wayland detected. Input injection FORCED (experimental).")
	}

	return injector, nil
}

// CaptureTargetWindow stores the active window so later paste can return focus to it.
func (s *KeyboardInjector) CaptureTargetWindow() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Never capture or activate a desktop window during a diagnostic run.
	if s.conf.DryRun || !s.enabled {
		s.targetWindow = nil
		return ""
	}
	label := activeWindowLabel()
	s.targetWindow = &targetWindow{
		handle: robotgo.GetActive(),
		label:  label,
	}
	return label
}

// FocusTargetWindow activates the window captured at recording start.
func (s *KeyboardInjector) FocusTargetWindow() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.targetWindow == nil {
		return nil
	}
	if !s.enabled {
		return ErrInjectionDisabled
	}
	robotgo.SetActive(s.targetWindow.handle)
	time.Sleep(120 * time.Millisecond)
	return nil
}

// IsTargetWindowActive reports whether the captured target window is active now.
func (s *KeyboardInjector) IsTargetWindowActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.targetActiveLocked()
}

func (s *KeyboardInjector) targetActiveLocked() bool {
	return s.targetWindow == nil || reflect.DeepEqual(robotgo.GetActive(), s.targetWindow.handle)
}

func activeWindowLabel() string {
	title := robotgo.GetTitle()
	if title != "" {
		return title
	}
	return fmt.Sprintf("PID:%d", robotgo.GetPid())
}

// Type simulates character-by-character typing.
func (s *KeyboardInjector) Type(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.conf.DryRun {
		log.Printf("[DRY-RUN] Would type %d bytes", len(text))
		return nil
	}

	if !s.enabled {
		return ErrInjectionDisabled
	}

	robotgo.Type(text)
	return nil
}

// Paste uses clipboard + Ctrl/Cmd+V to inject text instantly.
// Accepts restoreClipboard boolean to optionally preserve user's clipboard.
func (s *KeyboardInjector) Paste(text string, restoreClipboard bool) error {
	return s.PasteContext(context.Background(), text, restoreClipboard)
}

// PasteContext allows cancellation until V is pressed. After that point the
// target still needs time to read the clipboard before it can be restored.
func (s *KeyboardInjector) PasteContext(ctx context.Context, text string, restoreClipboard bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	if s.conf.DryRun {
		log.Printf("[DRY-RUN] Would paste %d bytes (restore=%v)", len(text), restoreClipboard)
		return nil
	}

	if !s.enabled {
		return ErrInjectionDisabled
	}

	ops := pasteOps{
		read:   robotgo.ReadAll,
		write:  robotgo.WriteAll,
		active: s.targetActiveLocked,
		down:   func(k string) error { return robotgo.KeyDown(k) },
		tap:    func(k string) error { return robotgo.KeyTap(k) },
		up:     func(k string) error { return robotgo.KeyUp(k) },
		sleep:  pasteDelay,
	}
	return ops.paste(ctx, s.conf, text, restoreClipboard)
}

type pasteOps struct {
	read          func() (string, error)
	write         func(string) error
	active        func() bool
	down, tap, up func(string) error
	sleep         func(context.Context, time.Duration)
}

func pasteDelay(ctx context.Context, delay time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(delay):
	}
}

// Clipboard APIs provide no atomic compare-and-swap. Check ownership as
// late as possible, both before the shortcut and before restoring the text.
func (ops pasteOps) paste(ctx context.Context, cfg Config, text string, restore bool) (err error) {
	if cfg.FocusDelay > 0 {
		ops.sleep(ctx, cfg.FocusDelay)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !cfg.DisableFocusGuard && !ops.active() {
		return errors.New("paste cancelled: target window changed")
	}
	var original string
	if restore {
		original, err = ops.read()
		if err != nil {
			return fmt.Errorf("save clipboard: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ops.write(text); err != nil {
		return fmt.Errorf("write clipboard: %w", err)
	}

	tapped := false
	if restore {
		defer func() {
			if tapped {
				if cfg.PasteDelay <= 0 {
					cfg.PasteDelay = 700 * time.Millisecond
				}
				ops.sleep(context.Background(), cfg.PasteDelay)
			}
			current, readErr := ops.read()
			if readErr != nil {
				err = errors.Join(err, fmt.Errorf("check clipboard before restore: %w", readErr))
			} else if current == text {
				if writeErr := ops.write(original); writeErr != nil {
					err = errors.Join(err, fmt.Errorf("restore clipboard: %w", writeErr))
				}
			}
		}()
	}

	if cfg.SettleDelay <= 0 {
		cfg.SettleDelay = 150 * time.Millisecond
	}
	ops.sleep(ctx, cfg.SettleDelay)
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := ops.read()
		if err != nil {
			return fmt.Errorf("verify clipboard: %w", err)
		}
		if current != text {
			return errors.New("paste cancelled: clipboard changed")
		}
		if !cfg.DisableFocusGuard && !ops.active() {
			return errors.New("paste cancelled: target window changed")
		}
		return ctx.Err()
	}
	if err := check(); err != nil {
		return err
	}

	modifier := "control"
	if runtime.GOOS == "darwin" {
		modifier = "command"
	}
	defer func() {
		if upErr := ops.up(modifier); upErr != nil {
			err = errors.Join(err, fmt.Errorf("release paste modifier: %w", upErr))
		}
	}()
	if err := ops.down(modifier); err != nil {
		return fmt.Errorf("press paste modifier: %w", err)
	}
	ops.sleep(ctx, 20*time.Millisecond)
	if err := check(); err != nil {
		return err
	}
	tapped = true
	if err := ops.tap("v"); err != nil {
		return fmt.Errorf("press paste key: %w", err)
	}
	ops.sleep(context.Background(), 20*time.Millisecond)
	return nil
}

// GetActiveWindow returns a string identifying the current foreground window.
// It uses title or PID depending on what robotgo provides best.
func (s *KeyboardInjector) GetActiveWindow() string {
	return activeWindowLabel()
}

// Enable toggles injection functionality.
func (s *KeyboardInjector) Enable(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enabled = v
}
