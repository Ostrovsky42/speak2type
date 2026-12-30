package merger

import "testing"

func TestProcessFinalWindowPreservesIndependentSpeech(t *testing.T) {
	for _, tc := range []struct{ name, first, second string }{
		{"repetition", "Да.", "Да."},
		{"shared prefix", "Я проверил отчёт.", "Я отправил письмо."},
		{"shared boundary", "один два", "два три"},
		{"formatting", "Абзац.\n\nНовый текст.", "Далі  буде."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewMergerService(DefaultConfig())
			if committed, pending := svc.ProcessFinalWindow(tc.first); committed != "" || pending != tc.first {
				t.Fatalf("first window = (%q, %q)", committed, pending)
			}
			if committed, pending := svc.ProcessFinalWindow(tc.second); committed != tc.first || pending != tc.second {
				t.Fatalf("second window = (%q, %q)", committed, pending)
			}
			if got := svc.Flush(); got != tc.second {
				t.Fatalf("Flush() = %q, want %q", got, tc.second)
			}
			if got := svc.Flush(); got != "" {
				t.Fatalf("duplicate flush: %q", got)
			}
			if got, want := svc.GetCommitted(), tc.first+" "+tc.second; got != want {
				t.Fatalf("GetCommitted() = %q, want %q", got, want)
			}
		})
	}
}

func TestProcessFinalWindowSilenceAndReset(t *testing.T) {
	svc := NewMergerService(DefaultConfig())
	svc.ProcessFinalWindow("Первая.")
	svc.ProcessFinalWindow("Вторая.")
	if committed, pending := svc.ProcessFinalWindow("  "); committed != "" || pending != "Вторая." {
		t.Fatalf("silence changed pending window: (%q, %q)", committed, pending)
	}
	svc.Reset()
	if got := svc.GetCommitted(); got != "" {
		t.Fatalf("previous session retained: %q", got)
	}
	if committed, pending := svc.ProcessFinalWindow("Новая."); committed != "" || pending != "Новая." {
		t.Fatalf("first window after reset = (%q, %q)", committed, pending)
	}
}

func TestMergerProcessAndFlush(t *testing.T) {
	svc := NewMergerService(DefaultConfig())

	committed, tentative := svc.Process("Привет мир")
	if committed != "" || tentative != "Привет мир" {
		t.Fatalf("first Process() = (%q, %q), want (%q, %q)", committed, tentative, "", "Привет мир")
	}

	flushed := svc.Flush()
	if flushed != "Привет мир" {
		t.Fatalf("Flush() = %q, want %q", flushed, "Привет мир")
	}
	if got := svc.GetCommitted(); got != "Привет мир" {
		t.Fatalf("GetCommitted() = %q, want %q", got, "Привет мир")
	}
}

func TestMergerCommitsAfterStableOverlap(t *testing.T) {
	svc := NewMergerService(Config{MinStability: 2})

	svc.Process("Привет мир")
	svc.Process("Привет мир")
	committed, tentative := svc.Process("Привет мир")

	if committed != "Привет мир" || tentative != "" {
		t.Fatalf("third Process() = (%q, %q), want (%q, %q)", committed, tentative, "Привет мир", "")
	}
}

func TestMergerCommitsPrefixThatFallsOutOfWindow(t *testing.T) {
	svc := NewMergerService(DefaultConfig())

	svc.Process("Привет мой")
	committed, tentative := svc.Process("мой дорогой друг")

	if committed != "Привет" {
		t.Fatalf("committed = %q, want %q", committed, "Привет")
	}
	if tentative != "мой дорогой друг" {
		t.Fatalf("tentative = %q, want %q", tentative, "мой дорогой друг")
	}
}

func TestMergerReset(t *testing.T) {
	svc := NewMergerService(DefaultConfig())
	svc.Process("Как дела?")
	svc.Reset()

	if got := svc.GetCommitted(); got != "" {
		t.Fatalf("GetCommitted() after Reset = %q, want empty", got)
	}
	if got := svc.Flush(); got != "" {
		t.Fatalf("Flush() after Reset = %q, want empty", got)
	}
}
