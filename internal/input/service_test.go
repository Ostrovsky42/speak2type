package input

import "testing"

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
}
