// Package notifications writes the emails customers and the shop get. A
// message is stored in the transaction of the business change it reports
// (Outbox) and sent afterwards by a Dispatcher, with bounded retries. A
// failed delivery is logged and never changes a booking, payment or account.
package notifications

import (
	"context"

	"webee_rentor/internal/platform/postgres"
)

// Message is one plain-text email.
type Message struct {
	To      string
	Subject string
	Body    string
	// Kind names the template, for logs (recipients are not logged).
	Kind string
}

// Sender delivers a message (smtpmail.Sender).
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// Writer stores a message in the caller's transaction q (Outbox). A
// non-empty key stores it at most once.
type Writer interface {
	Put(ctx context.Context, q postgres.Querier, key string, m Message) error
}
