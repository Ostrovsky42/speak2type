//go:build tinyasr && cgo

package asr

/*
#cgo CFLAGS: -I${SRCDIR}/../../third_party/tinyasr/include
#cgo LDFLAGS: -L${SRCDIR}/../../third_party/lib -ltinyasr
#cgo linux LDFLAGS: -ldl -lpthread -lm
#cgo darwin LDFLAGS: -framework CoreFoundation -liconv
#include <stdlib.h>
#include <tinyasr.h>
#include <tinylid.h>
*/
import "C"

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"unsafe"
)

// A provider owns one loaded pack. Each completed VAD window gets a new
// full-context decoder. No native object or audio crosses a provider swap.
type tinyASRProvider struct {
	mu        sync.Mutex
	model     *C.tinyasr_models
	lid       *C.TinylidModel
	languages []string
	lang      string
	prompt    string
	vadPath   string
	lidPath   string
	threads   C.uint32_t
}

func newTinyASRProvider(cfg ASRConfig) (Provider, error) {
	if cfg.SampleRate != 16000 {
		return nil, fmt.Errorf("TinyASR requires 16000 Hz mono, got %d Hz", cfg.SampleRate)
	}
	if version := C.tinyasr_version(); version != 10 {
		return nil, fmt.Errorf("unsupported TinyASR API %d, expected 10: run make deps", version)
	}
	if cfg.VADPath == "" {
		cfg.VADPath = DefaultConfig().VADPath
	}
	if cfg.LIDPath == "" {
		cfg.LIDPath = DefaultConfig().LIDPath
	}
	if cfg.Threads <= 0 {
		cfg.Threads = DefaultConfig().Threads
	}
	modelPath := C.CString(cfg.ModelPath)
	defer C.free(unsafe.Pointer(modelPath))
	vadPath := C.CString(cfg.VADPath)
	defer C.free(unsafe.Pointer(vadPath))
	var msg [512]C.char
	model := C.tinyasr_load_file(modelPath, vadPath, &msg[0], C.size_t(len(msg)))
	if model == nil {
		return nil, fmt.Errorf("load TinyASR %q with VAD %q: %s", cfg.ModelPath, cfg.VADPath, C.GoString(&msg[0]))
	}
	p := &tinyASRProvider{
		model:   model,
		vadPath: cfg.VADPath,
		lidPath: cfg.LIDPath,
		prompt:  cfg.Prompt,
		threads: C.uint32_t(cfg.Threads),
	}
	C.tinyasr_set_threads(model, p.threads)
	for i, n := C.uint32_t(0), C.tinyasr_lang_count(model); i < n; i++ {
		p.languages = append(p.languages, C.GoString(C.tinyasr_lang(model, i)))
	}
	if err := p.SetLanguageMode(cfg.LanguageMode); err != nil {
		_ = p.Close()
		return nil, err
	}
	return p, nil
}

func (p *tinyASRProvider) SetLanguageMode(lang string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.model == nil {
		return fmt.Errorf("TinyASR is closed")
	}
	lang = strings.TrimSpace(lang)
	if lang == "" || strings.EqualFold(lang, "auto") {
		if len(p.languages) == 0 {
			return fmt.Errorf("TinyASR model has no languages")
		}
		if len(p.languages) > 1 && p.lid == nil {
			if err := p.loadLID(); err != nil {
				return err
			}
		}
		p.lang = "auto"
		return nil
	}
	for _, code := range p.languages {
		if strings.EqualFold(code, lang) {
			p.lang = code
			return nil
		}
	}
	return fmt.Errorf("TinyASR language %q unavailable in this pack (use auto or %s)", lang, strings.Join(p.languages, ", "))
}

// Load only when auto is requested. Both C calls copy their input buffers.
func (p *tinyASRProvider) loadLID() error {
	data, err := os.ReadFile(p.lidPath)
	if err != nil {
		return fmt.Errorf("TinyLID required for auto: %w", err)
	}
	vad, err := os.ReadFile(p.vadPath)
	if err != nil {
		return fmt.Errorf("read TinyLID VAD: %w", err)
	}
	lid := C.tinylid_load((*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(data))), C.size_t(len(data)))
	if lid == nil {
		return fmt.Errorf("invalid TinyLID model %q", p.lidPath)
	}
	if C.tinylid_set_vad(lid, (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(vad))), C.size_t(len(vad))) != 0 {
		C.tinylid_free(lid)
		return fmt.Errorf("invalid TinyLID VAD %q", p.vadPath)
	}
	C.tinylid_set_threads(lid, p.threads)
	p.lid = lid
	return nil
}

func (p *tinyASRProvider) language(samples []float32) (string, error) {
	if p.lang != "auto" {
		return p.lang, nil
	}
	if len(p.languages) == 1 {
		return p.languages[0], nil
	}
	candidates := C.CString(strings.Join(p.languages, ","))
	defer C.free(unsafe.Pointer(candidates))
	var code [32]C.char
	switch C.tinylid_detect(p.lid, (*C.float)(&samples[0]), C.size_t(len(samples)), candidates, &code[0], C.size_t(len(code)), nil) {
	case 0:
		return "", nil // No detected speech. Never guess a fallback language.
	case 1:
		return C.GoString(&code[0]), nil
	default:
		return "", fmt.Errorf("TinyLID detection failed")
	}
}

func (p *tinyASRProvider) Transcribe(ctx context.Context, samples []float32) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.model == nil {
		return "", fmt.Errorf("TinyASR is closed")
	}
	if len(samples) == 0 || ctx.Err() != nil {
		return "", ctx.Err()
	}
	lang, err := p.language(samples)
	if err != nil {
		return "", err
	}
	if lang == "" || ctx.Err() != nil {
		return "", ctx.Err()
	}
	code := C.CString(lang)
	defer C.free(unsafe.Pointer(code))
	var msg [512]C.char
	file := C.tinyasr_file_new(p.model, code, 0, &msg[0], C.size_t(len(msg)))
	if file == nil {
		return "", fmt.Errorf("create TinyASR decoder: %s", C.GoString(&msg[0]))
	}
	defer C.tinyasr_file_free(file)
	if p.prompt != "" {
		prompt := C.CString(p.prompt)
		C.tinyasr_file_set_context(file, nil, nil, prompt, 0)
		C.free(unsafe.Pointer(prompt))
	}

	var text strings.Builder
	for len(samples) > 0 {
		n := min(len(samples), 16000)
		C.tinyasr_file_push(file, (*C.float)(&samples[0]), C.size_t(n))
		samples = samples[n:]
		if err := drainTinyASR(ctx, file, &text); err != nil {
			return "", err
		}
	}
	C.tinyasr_file_finish(file)
	if err := drainTinyASR(ctx, file, &text); err != nil {
		return "", err
	}
	return text.String(), nil
}

func drainTinyASR(ctx context.Context, file *C.tinyasr_file, text *strings.Builder) error {
	for ctx.Err() == nil {
		words := C.tinyasr_file_next(file)
		if words == nil {
			break
		}
		// The returned string is valid only until the next call on file.
		if err := appendTinyASRWords(text, C.GoString(words)); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func appendTinyASRWords(text *strings.Builder, raw string) error {
	var words []struct {
		Text string `json:"text"`
		Join bool   `json:"join"`
	}
	if err := json.Unmarshal([]byte(raw), &words); err != nil {
		return fmt.Errorf("decode TinyASR words: %w", err)
	}
	for _, word := range words {
		if word.Text == "" {
			continue
		}
		if text.Len() > 0 && !word.Join {
			text.WriteByte(' ')
		}
		text.WriteString(word.Text)
	}
	return nil
}

func (p *tinyASRProvider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lid != nil {
		C.tinylid_free(p.lid)
		p.lid = nil
	}
	if p.model != nil {
		C.tinyasr_free(p.model)
		p.model = nil
	}
	return nil
}
