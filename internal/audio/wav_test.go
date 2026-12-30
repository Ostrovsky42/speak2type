package audio

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func wavFixture() []byte {
	b := []byte("RIFF\x00\x00\x00\x00WAVE")
	add := func(id string, data []byte) {
		b = append(b, id...)
		b = binary.LittleEndian.AppendUint32(b, uint32(len(data)))
		b = append(b, data...)
		if len(data)%2 != 0 {
			b = append(b, 0)
		}
	}
	add("fmt ", []byte{1, 0, 1, 0, 0x80, 0x3e, 0, 0, 0, 0x7d, 0, 0, 2, 0, 16, 0})
	add("LIST", []byte("INFO"))
	add("JUNK", []byte{1, 2, 3})
	add("data", []byte{0, 0x80, 0, 0, 0, 0x40})
	add("JUNK", []byte{0xff, 0xff})
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	return b
}

func TestReadWavFileSkipsMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "speech.wav")
	if err := os.WriteFile(path, wavFixture(), 0600); err != nil {
		t.Fatal(err)
	}
	samples, err := ReadWavFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(samples, []float32{-1, 0, 0.5}) {
		t.Fatalf("unexpected samples: %v", samples)
	}
}

func TestReadWavFileRejectsInvalidChunks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset int
		value  byte
	}{
		{"float", 20, 3},
		{"stereo", 22, 2},
		{"wrong sample rate", 24, 0},
		{"wrong bit depth", 34, 8},
		{"truncated LIST", 40, 255},
		{"odd PCM byte count", 64, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := wavFixture()
			b[tc.offset] = tc.value
			path := filepath.Join(t.TempDir(), "bad.wav")
			if err := os.WriteFile(path, b, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadWavFile(path); err == nil {
				t.Fatal("accepted invalid WAV")
			}
		})
	}
}
