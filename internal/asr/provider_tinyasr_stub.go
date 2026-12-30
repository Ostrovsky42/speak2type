//go:build !tinyasr || !cgo

package asr

import "fmt"

func newTinyASRProvider(ASRConfig) (Provider, error) {
	return nil, fmt.Errorf("TinyASR requires cgo and the tinyasr build tag: run make deps build")
}
