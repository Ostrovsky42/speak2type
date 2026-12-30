package e2e

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
)

// Score lowercase runs of Unicode letters and digits. Punctuation, including
// apostrophes and hyphens, separates words. No transliteration or stemming.
func asrWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// Levenshtein distance with unit cost for each word substitution, insertion
// or deletion. An empty hypothesis counts as deleting every reference word.
func wordDistance(ref, hyp []string) int {
	row := make([]int, len(hyp)+1)
	for j := range row {
		row[j] = j
	}
	for i, want := range ref {
		diagonal := row[0]
		row[0] = i + 1
		for j, got := range hyp {
			above := row[j+1]
			if got == want {
				row[j+1] = diagonal
			} else {
				row[j+1] = 1 + min(diagonal, above, row[j])
			}
			diagonal = above
		}
	}
	return row[len(hyp)]
}

type asrMetrics struct {
	samples, edits, words, changed int
	latencies                      []time.Duration
}

// Pool edit counts and raw timings across clips. Averaging per-clip WERs
// or percentiles would weight short references and tail latencies incorrectly.
func (m *asrMetrics) add(clip asrMetrics) {
	m.samples += clip.samples
	m.edits += clip.edits
	m.words += clip.words
	m.changed += clip.changed
	m.latencies = append(m.latencies, clip.latencies...)
}

func (m asrMetrics) werPercent() float64 {
	return 100 * float64(m.edits) / float64(m.words)
}

// Each comparison has at least one timed run. Nearest rank is ceil(0.95*n).
func (m asrMetrics) p95() time.Duration {
	times := slices.Clone(m.latencies)
	slices.Sort(times)
	return times[(95*len(times)+99)/100-1]
}

func TestCompareASRMetrics(t *testing.T) {
	for _, tc := range []struct {
		ref, hyp string
		edits    int
	}{
		{"ХТО, водой! 42", "хто—ВОДОЙ 42", 0},
		{"п’ять разів", "П'ЯТЬ-РАЗІВ.", 0},
		{"one two", "one three", 1},
		{"one two", "one one two", 1},
		{"one two", "two", 1},
		{"one two three", "three two", 2},
		{"на його місці", "", 3},
		{"", "one two", 2},
		{"", "", 0},
	} {
		if got := wordDistance(asrWords(tc.ref), asrWords(tc.hyp)); got != tc.edits {
			t.Errorf("distance(%q, %q) = %d, want %d", tc.ref, tc.hyp, got, tc.edits)
		}
	}
	clip := asrMetrics{words: 1, edits: 2, latencies: []time.Duration{10, 9, 8, 7, 6, 5, 4, 3, 2, 1}}
	if clip.werPercent() != 200 || clip.p95() != 10 {
		t.Errorf("single clip: WER=%v p95=%v, want 200%% and 10ns", clip.werPercent(), clip.p95())
	}
	var pooled asrMetrics
	pooled.add(clip)
	pooled.add(asrMetrics{words: 9, edits: 1, latencies: []time.Duration{20, 19, 18, 17, 16, 15, 14, 13, 12, 11}})
	if pooled.werPercent() != 30 || pooled.p95() != 19 {
		t.Errorf("pooled: WER=%v p95=%v, want 30%% and 19ns", pooled.werPercent(), pooled.p95())
	}
}
