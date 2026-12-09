package httpapi

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/money"
	"webee_rentor/internal/payments"
	"webee_rentor/internal/payments/payos"
	"webee_rentor/internal/rentals/rentalsapp"
)

// WebhookVerifier checks a provider notification on its raw bytes.
type WebhookVerifier interface {
	ParseWebhook(body []byte) (payos.Notification, error)
}

var (
	errGatewayUnavailable = &apiError{Status: http.StatusConflict, Code: "payments.gateway_unavailable", Message: "online payment is not available"}
	errInvalidSignature   = &apiError{Status: http.StatusUnauthorized, Code: "payments.invalid_signature", Message: "the notification signature is not valid"}
)

// webhookBody bounds a provider notification; payOS sends well under 2 KiB.
const webhookBody = 16 << 10

type paymentOptionDTO struct {
	Purpose payments.OnlinePurpose `json:"purpose"`
	Amount  moneyDTO               `json:"amount"`
}

type paymentSessionDTO struct {
	ID          payments.PaymentID     `json:"id"`
	BookingID   string                 `json:"booking_id"`
	BookingCode string                 `json:"booking_code"`
	Purpose     payments.OnlinePurpose `json:"purpose"`
	Channel     string                 `json:"channel"`
	Amount      moneyDTO               `json:"amount"`
	Status      payments.PaymentStatus `json:"status"`
	CheckoutURL string                 `json:"checkout_url"`
	ExpiresAt   time.Time              `json:"expires_at"`
}

func sessionOf(v rentalsapp.SessionView) paymentSessionDTO {
	return paymentSessionDTO{
		ID: v.ID, BookingID: string(v.BookingID), BookingCode: v.BookingCode, Purpose: v.Purpose, Channel: v.Channel,
		Amount: moneyOf(v.Amount), Status: v.Status, CheckoutURL: v.CheckoutURL, ExpiresAt: v.ExpiresAt,
	}
}

// startPaymentSession starts a hosted payment. The body names what to pay
// for, never how much: the amount comes from the ledger.
func (s *Server) startPaymentSession(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	id, err := bookingID(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	type body struct {
		Purpose        payments.OnlinePurpose `json:"purpose"`
		Channel        string                 `json:"channel"`
		IdempotencyKey string                 `json:"idempotency_key"`
	}
	in, err := decodeSmall[body](w, r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if len(in.IdempotencyKey) > maxIDLength || len(in.Channel) > 32 {
		writeError(w, r, errInvalidBody)
		return
	}
	v, err := s.svc.Rentals.StartOnlinePayment(r.Context(), p, id, in.Purpose, in.Channel, in.IdempotencyKey)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, sessionOf(v))
}

func (s *Server) paymentSession(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, r, err)
		return
	}
	v, err := s.svc.Rentals.PaymentSession(r.Context(), p, payments.PaymentID(id))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sessionOf(v))
}

// paymentWebhook receives payOS notifications. No session or CSRF applies:
// the signature over the raw body is the authentication. The answer is 2xx
// whenever retrying cannot help (unknown order, a mismatch kept for review),
// so payOS does not retry forever; storage errors answer 500 to be retried.
func (s *Server) paymentWebhook(w http.ResponseWriter, r *http.Request) {
	if s.svc.Webhooks == nil {
		writeError(w, r, errGatewayUnavailable)
		return
	}
	if err := s.limit(r, "webhook-ip", s.clientIP(r), s.cfg.RateLimits.WebhookPerIP); err != nil {
		writeError(w, r, err)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, webhookBody))
	if err != nil {
		writeError(w, r, errBodyTooLarge)
		return
	}
	n, err := s.svc.Webhooks.ParseWebhook(raw)
	if err != nil {
		slog.WarnContext(r.Context(), "payment webhook refused", "error", err)
		writeError(w, r, errInvalidSignature)
		return
	}
	ok := map[string]bool{"success": true}
	if !n.Paid {
		slog.InfoContext(r.Context(), "payment webhook without a successful transfer", "order_code", n.OrderCode)
		writeJSON(w, http.StatusOK, ok)
		return
	}
	amount, err := money.New(n.Amount, money.Currency(n.Currency))
	if err != nil {
		amount, _ = money.New(n.Amount, money.VND) // the ledger then refuses the currency
		if n.Currency != "" && n.Currency != string(money.VND) {
			slog.ErrorContext(r.Context(), "payment webhook in an unexpected currency", "order_code", n.OrderCode)
			noteErrorCode(r, "payments.provider_mismatch")
			writeJSON(w, http.StatusOK, ok)
			return
		}
	}
	outcome, err := s.svc.Rentals.ApplyGatewayPayment(r.Context(), rentalsapp.GatewayPaid{
		OrderCode: n.OrderCode, LinkID: n.LinkID, Amount: amount, Reference: n.Reference,
	})
	switch {
	case errors.Is(err, rentalsapp.ErrUnknownGatewayOrder):
		// Also the sample payOS sends when the webhook URL is registered.
		slog.InfoContext(r.Context(), "payment webhook for an unknown order", "order_code", n.OrderCode)
	case errors.Is(err, payments.ErrProviderMismatch), errors.Is(err, payments.ErrInvalidTransition):
		// Money that does not match what was asked: alert and keep for review.
		slog.ErrorContext(r.Context(), "payment webhook does not match its payment", "order_code", n.OrderCode, "error", err)
		noteErrorCode(r, "payments.provider_mismatch")
	case err != nil:
		writeError(w, r, err)
		return
	default:
		slog.InfoContext(r.Context(), "payment webhook applied", "order_code", n.OrderCode, "outcome", outcome)
	}
	writeJSON(w, http.StatusOK, ok)
}
