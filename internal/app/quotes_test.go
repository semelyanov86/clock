package app

import (
	"context"
	"errors"
	"testing"

	"github.com/semelyanov86/clock/internal/config"
	"github.com/semelyanov86/clock/internal/model"
)

// quoteTextStub answers with a quote of its text, or fails when it is empty.
type quoteTextStub struct{ text string }

func (s *quoteTextStub) Fetch(context.Context) ([]model.Quote, error) {
	if s.text == "" {
		return nil, errors.New("down")
	}
	return []model.Quote{{Text: s.text}}, nil
}

// TestDoQuoteTextBackup: the backup only fills an empty card, and the main
// source takes over as soon as it answers.
func TestDoQuoteTextBackup(t *testing.T) {
	t.Parallel()
	main, backup := &quoteTextStub{}, &quoteTextStub{}
	a := New(config.Config{ClockTZ: "UTC"}, testLogger(), Deps{QuoteText: main, QuoteBackup: backup})

	steps := []struct{ name, main, backup, want string }{
		{"both down", "", "", ""},
		{"backup fills the empty card", "", "backup", "backup"},
		{"main takes over", "main", "backup", "main"},
		{"a failure keeps the main quotes", "", "backup", "main"},
	}
	for _, st := range steps {
		main.text, backup.text = st.main, st.backup
		a.doQuoteText(t.Context())
		got := ""
		if qs := a.store.snapshot(a.now()).Quotes; len(qs) > 0 {
			got = qs[0].Text
		}
		if got != st.want {
			t.Errorf("%s: quote = %q, want %q", st.name, got, st.want)
		}
	}
}
