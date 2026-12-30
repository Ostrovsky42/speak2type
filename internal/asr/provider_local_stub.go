//go:build no_whisper

package asr

import "fmt"

// WhisperEnabled reports whether the binary includes whisper.cpp.
const WhisperEnabled = false

// NewLocalProvider is unavailable when the no_whisper build tag is set.
func NewLocalProvider(config ASRConfig) (Provider, error) {
	return nil, fmt.Errorf("whisper.cpp is disabled: rebuild with make WITH_WHISPER=1 deps build")
}
