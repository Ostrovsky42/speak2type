package audio

import (
	"encoding/binary"
	"fmt"
	"os"
)

// ReadWavFile reads 16 kHz mono PCM16 WAV fixtures for regression tests.
func ReadWavFile(path string) ([]float32, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, fmt.Errorf("not a valid RIFF/WAVE file")
	}

	le := binary.LittleEndian
	end := int64(le.Uint32(b[4:8])) + 8
	if end < 12 || end > int64(len(b)) {
		return nil, fmt.Errorf("invalid RIFF size")
	}

	// Metadata such as LIST can precede or follow the audio. Each chunk
	// starts on a two-byte boundary, but its size excludes the padding.
	haveFormat := false
	for rest := b[12:end]; len(rest) >= 8; {
		id := string(rest[:4])
		size := int64(le.Uint32(rest[4:8]))
		next := 8 + size + size%2
		if next > int64(len(rest)) {
			return nil, fmt.Errorf("truncated WAV chunk %q", id)
		}
		chunk := rest[8 : 8+size]
		rest = rest[next:]
		switch id {
		case "fmt ":
			if len(chunk) < 16 || le.Uint16(chunk) != 1 || le.Uint16(chunk[2:]) != 1 ||
				le.Uint32(chunk[4:]) != 16000 || le.Uint16(chunk[12:]) != 2 || le.Uint16(chunk[14:]) != 16 {
				return nil, fmt.Errorf("expected 16 kHz mono PCM16 WAV")
			}
			haveFormat = true
		case "data":
			if !haveFormat || size%2 != 0 {
				return nil, fmt.Errorf("invalid WAV data or missing format")
			}
			samples := make([]float32, len(chunk)/2)
			for i := range samples {
				samples[i] = float32(int16(le.Uint16(chunk[2*i:]))) / 32768
			}
			return samples, nil
		}
	}
	return nil, fmt.Errorf("missing WAV data chunk")
}
