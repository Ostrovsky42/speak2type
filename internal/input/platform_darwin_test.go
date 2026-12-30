//go:build darwin

package input

import "testing"

// Check for the system tools without typing, reading the clipboard, or
// requesting Accessibility permissions on the build machine.
func TestDarwinInputDependencies(t *testing.T) {
	if _, err := newPlatformInput(); err != nil {
		t.Fatal(err)
	}
}
