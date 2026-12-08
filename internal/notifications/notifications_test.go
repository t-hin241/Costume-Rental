package notifications_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"webee_rentor/internal/notifications"
	"webee_rentor/internal/platform/postgres"
)

// fakeSender is a mail server: it fails the first failures sends.
type fakeSender struct {
	mu       sync.Mutex
	failures int
	sent     []notifications.Message
}

func (f *fakeSender) Send(_ context.Context, m notifications.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failures > 0 {
		f.failures--
		return errors.New("550 " + m.To + " temporarily unavailable")
	}
	f.sent = append(f.sent, m)
	return nil
}

func (f *fakeSender) messages() []notifications.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]notifications.Message(nil), f.sent...)
}

// stored is one message written to the outbox.
type stored struct {
	key string
	msg notifications.Message
}

// fakeWriter records what the mail templates write, without a database.
type fakeWriter struct{ got []stored }

func (w *fakeWriter) Put(_ context.Context, _ postgres.Querier, key string, m notifications.Message) error {
	w.got = append(w.got, stored{key, m})
	return nil
}

func (w *fakeWriter) messages() []notifications.Message {
	out := make([]notifications.Message, len(w.got))
	for i, s := range w.got {
		out[i] = s.msg
	}
	return out
}

func TestAccountMailLinksCarryTheTokenInTheFragment(t *testing.T) {
	w := &fakeWriter{}
	m, err := notifications.NewAccountMail(w, "https://shop.example.vn/", "Webee", false)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Date(2026, 11, 1, 2, 30, 0, 0, time.UTC)
	ctx := context.Background()
	_ = m.VerifyEmail(ctx, nil, "a@example.test", "TOKEN123", exp)
	_ = m.PasswordReset(ctx, nil, "a@example.test", "TOKEN456", exp)
	_ = m.AccountExists(ctx, nil, "a@example.test")
	got := w.messages()
	if len(got) != 3 {
		t.Fatalf("messages = %v", got)
	}
	if !strings.Contains(got[0].Body, "https://shop.example.vn/verify-email#token=TOKEN123") ||
		!strings.Contains(got[0].Body, "09:30 01/11/2026") {
		t.Fatalf("verification body:\n%s", got[0].Body)
	}
	if !strings.Contains(got[1].Body, "https://shop.example.vn/reset-password#token=TOKEN456") {
		t.Fatalf("reset body:\n%s", got[1].Body)
	}
	if strings.Contains(got[2].Body, "token") || !strings.Contains(got[2].Body, "https://shop.example.vn/forgot-password") {
		t.Fatalf("account-exists body:\n%s", got[2].Body)
	}
	for _, s := range w.got {
		if s.key != "" {
			t.Fatalf("account emails are never deduplicated, got key %q", s.key)
		}
	}

	for _, bad := range []string{"http://shop.example.vn", "shop.example.vn", "https://shop.example.vn/?a=1"} {
		if _, err := notifications.NewAccountMail(w, bad, "Webee", false); err == nil {
			t.Errorf("base URL %q accepted", bad)
		}
	}
	if _, err := notifications.NewAccountMail(w, "http://localhost:3000", "Webee", true); err != nil {
		t.Errorf("local http must be allowed in development: %v", err)
	}
}
