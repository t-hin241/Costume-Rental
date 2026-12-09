package rentalsapp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/money"
	"webee_rentor/internal/payments"
	"webee_rentor/internal/payments/paymentspg"
	"webee_rentor/internal/payments/payos"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalspg"
)

// Gateway is the hosted checkout the customer pays on (decision D57). The
// payos package implements it; tests use a fake.
type Gateway interface {
	Provider() string
	CreateLink(ctx context.Context, r payos.LinkRequest) (payos.Link, error)
	LinkStatus(ctx context.Context, orderCode int64) (payos.LinkState, error)
	CancelLink(ctx context.Context, orderCode int64, reason string) error
}

// GatewayConfig sets up online payment.
type GatewayConfig struct {
	Gateway Gateway
	// ReturnURL is the frontend page the provider sends the customer back to
	// (APP_BASE_URL/payment/return); the session ID is added as ?session=.
	ReturnURL string
	// SessionTTL is how long a payment link may be paid, capped by the hold
	// of a pending booking.
	SessionTTL time.Duration
	// Channels are the payment channels shown to customers.
	Channels []string
}

// WithGateway enables online payment.
func WithGateway(c GatewayConfig) Option { return func(s *Service) { s.gateway = &c } }

var (
	ErrGatewayUnavailable = domainerr.New(domainerr.KindConflict, "payments.gateway_unavailable", "online payment is not available")
	ErrGatewayFailed      = domainerr.New(domainerr.KindConflict, "payments.gateway_failed", "the payment gateway could not start the payment, try again later")
	ErrNotPayableOnline   = domainerr.New(domainerr.KindInvalidState, "payments.not_payable_online", "this booking cannot be paid online now")
	ErrSessionStarting    = domainerr.New(domainerr.KindConflict, "payments.session_starting", "the payment is still being prepared, try again in a moment")
	// ErrUnknownGatewayOrder: a notification for an order this system never
	// created, such as the test payOS sends when the webhook is registered.
	ErrUnknownGatewayOrder = domainerr.New(domainerr.KindNotFound, "payments.unknown_order", "no payment has this order code")
)

// minSessionTime is the least time a customer gets to pay; a hold closer to
// its end is refused rather than offered a link that expires at once.
const minSessionTime = 2 * time.Minute

// OnlinePayment reports whether online payment is on and through which
// channels, for the storefront.
func (s *Service) OnlinePayment() (bool, []string) {
	if s.gateway == nil {
		return false, nil
	}
	return true, s.gateway.Channels
}

// SessionView is a payment session as the customer sees it. Status is the
// payment's status: only the server knows the result.
type SessionView struct {
	ID          payments.PaymentID
	BookingID   rentals.BookingID
	BookingCode string
	Purpose     payments.OnlinePurpose
	Channel     string
	Amount      money.Money
	Status      payments.PaymentStatus
	CheckoutURL string
	ExpiresAt   time.Time
}

// onlineOptions is what the booking's customer may pay online now; empty
// for anyone else, when online payment is off or the booking is past it.
func (s *Service) onlineOptions(p identity.Principal, b *rentals.Booking, l *payments.Ledger) []payments.OnlineOption {
	if s.gateway == nil || p.UserID != b.CustomerID || !b.PayableOnline(s.now().UTC()) {
		return nil
	}
	return l.OnlineOptions()
}

// StartOnlinePayment starts a hosted payment of the booking's customer. The
// amount comes from the ledger, never from the client. A retry with the same
// key, or a second request while a session for the purpose is open, returns
// that session, so the customer is never asked twice for the same money.
func (s *Service) StartOnlinePayment(ctx context.Context, p identity.Principal, id rentals.BookingID, purpose payments.OnlinePurpose, channel, key string) (SessionView, error) {
	if s.gateway == nil {
		return SessionView{}, ErrGatewayUnavailable
	}
	if strings.TrimSpace(key) == "" {
		return SessionView{}, domainerr.Invalid("idempotency_key", "required")
	}
	if !contains(s.gateway.Channels, channel) {
		return SessionView{}, domainerr.Invalid("channel", "not offered")
	}
	g := s.gateway.Gateway
	var session paymentspg.GatewaySession
	var code string
	created := false
	_, err := s.withLedger(ctx, id, func(tx pgx.Tx, b *rentals.Booking, l *payments.Ledger, now time.Time) ([]rentals.Transition, error) {
		created = false
		if _, err := rentals.Authorize(p, rentals.ActionRead, b); err != nil {
			return nil, err
		}
		if p.UserID != b.CustomerID {
			return nil, fmt.Errorf("pay booking %s for its customer: %w", id, identity.ErrForbidden)
		}
		code = b.Code
		idem := string(id) + ":online:" + key
		for _, pay := range l.Payments {
			if pay.IdempotencyKey == idem {
				var err error
				session, err = paymentspg.Session(ctx, tx, pay.ID)
				return nil, err
			}
		}
		open, err := paymentspg.OpenSessions(ctx, tx, string(id))
		if err != nil {
			return nil, err
		}
		for _, o := range open {
			if _, pending := l.PendingGatewayPayment(o.PaymentID); pending && o.Purpose == purpose && now.Before(o.ExpiresAt) {
				session = o
				return nil, nil
			}
		}
		if !b.PayableOnline(now) {
			return nil, fmt.Errorf("booking %s: %w", id, ErrNotPayableOnline)
		}
		option, err := l.OnlineOption(purpose)
		if err != nil {
			return nil, err
		}
		expires := b.OnlinePaymentDeadline(now, s.gateway.SessionTTL)
		if expires.Sub(now) < minSessionTime {
			return nil, fmt.Errorf("booking %s: %w", id, rentals.ErrHoldExpired)
		}
		pay, _, err := l.StartGatewayPayment(payments.NewPaymentRequest{
			ID: payments.PaymentID(s.newID()), IdempotencyKey: idem, Method: payments.MethodGateway, Provider: g.Provider(),
			Portions: option.Portions, Actor: p.Actor(), Now: now,
		})
		if err != nil {
			return nil, err
		}
		orderCode, err := paymentspg.NextOrderCode(ctx, tx)
		if err != nil {
			return nil, err
		}
		session = paymentspg.GatewaySession{
			PaymentID: pay.ID, BookingRef: string(id), Provider: g.Provider(), OrderCode: orderCode, Purpose: purpose,
			Channel: channel, ExpiresAt: expires, CreatedAt: now,
		}
		if err := paymentspg.InsertSession(ctx, tx, session); err != nil {
			return nil, err
		}
		created = true
		return nil, s.auditMoney(ctx, tx, "payment.gateway_started", "payment", string(pay.ID), string(id), string(purpose), pay.Amount, p.Actor(), now)
	})
	if err != nil {
		return SessionView{}, err
	}
	if created {
		// The provider is called after commit: no outside I/O in a transaction.
		if err := s.createLink(ctx, &session, code); err != nil {
			return SessionView{}, err
		}
	} else if session.CheckoutURL == "" && session.ClosedAt == nil {
		return SessionView{}, ErrSessionStarting
	}
	return s.sessionView(ctx, session)
}

// createLink asks the provider for the session's link. On failure the payment
// is given up at once, so its amount can be asked for again.
func (s *Service) createLink(ctx context.Context, session *paymentspg.GatewaySession, bookingCode string) error {
	g := s.gateway.Gateway
	ret, err := url.Parse(s.gateway.ReturnURL)
	if err != nil {
		return fmt.Errorf("return URL: %w", err)
	}
	q := ret.Query()
	q.Set("session", string(session.PaymentID))
	ret.RawQuery = q.Encode()
	pay, err := s.sessionPayment(ctx, *session)
	if err != nil {
		return err
	}
	link, err := g.CreateLink(ctx, payos.LinkRequest{
		OrderCode: session.OrderCode, Amount: pay.Amount.Amount(), Description: transferNote(bookingCode),
		ReturnURL: ret.String(), CancelURL: ret.String(), ExpiresAt: session.ExpiresAt,
	})
	if err != nil {
		slog.ErrorContext(ctx, "payment link not created", "payment_id", session.PaymentID, "error", err)
		if gerr := s.giveUpSession(ctx, *session, "link not created"); gerr != nil {
			slog.ErrorContext(ctx, "payment without link not given up; reconciliation will", "payment_id", session.PaymentID, "error", gerr)
		}
		return ErrGatewayFailed
	}
	if err := paymentspg.SetSessionLink(ctx, s.pool, session.PaymentID, link.CheckoutURL, link.LinkID); err != nil {
		return err
	}
	session.CheckoutURL, session.ProviderLinkID = link.CheckoutURL, link.LinkID
	return nil
}

// transferNote is what the customer's bank transfer carries: the booking
// code without its prefix, 8 characters, within the 9 payOS allows for every
// bank account.
func transferNote(code string) string {
	return strings.ReplaceAll(strings.TrimPrefix(code, "BK-"), "-", "")
}

func (s *Service) sessionPayment(ctx context.Context, session paymentspg.GatewaySession) (payments.Payment, error) {
	l, _, err := paymentspg.LoadLedger(ctx, s.pool, session.BookingRef, false)
	if err != nil {
		return payments.Payment{}, err
	}
	for _, pay := range l.Payments {
		if pay.ID == session.PaymentID {
			return pay, nil
		}
	}
	return payments.Payment{}, fmt.Errorf("payment %s: %w", session.PaymentID, payments.ErrNotFound)
}

func (s *Service) sessionView(ctx context.Context, session paymentspg.GatewaySession) (SessionView, error) {
	pay, err := s.sessionPayment(ctx, session)
	if err != nil {
		return SessionView{}, err
	}
	b, _, err := rentalspg.LoadBooking(ctx, s.pool, rentals.BookingID(session.BookingRef), false)
	if err != nil {
		return SessionView{}, err
	}
	return SessionView{
		ID: session.PaymentID, BookingID: b.ID, BookingCode: b.Code, Purpose: session.Purpose, Channel: session.Channel,
		Amount: pay.Amount, Status: pay.Status, CheckoutURL: session.CheckoutURL, ExpiresAt: session.ExpiresAt,
	}, nil
}

// PaymentSession reads a session for the booking's customer or someone who
// reads payments. Anyone else gets not found.
func (s *Service) PaymentSession(ctx context.Context, p identity.Principal, id payments.PaymentID) (SessionView, error) {
	session, err := paymentspg.Session(ctx, s.pool, id)
	if err != nil {
		return SessionView{}, err
	}
	b, _, err := rentalspg.LoadBooking(ctx, s.pool, rentals.BookingID(session.BookingRef), false)
	if err != nil {
		return SessionView{}, err
	}
	if p.UserID != b.CustomerID && !p.Can(identity.PermPaymentRead) {
		return SessionView{}, postgres.ErrNotFound
	}
	return s.sessionView(ctx, session)
}

// GatewayPaid is a provider report, already verified by the adapter, that a
// link was paid.
type GatewayPaid struct {
	OrderCode int64
	LinkID    string
	Amount    money.Money
	// Reference is the bank's transaction reference, kept in the audit.
	Reference string
}

// ApplyGatewayPayment records a paid link: the ledger checks provider, amount
// and currency, counts each link once however often it is reported (webhook
// and reconciliation share one event ID), and flags money that arrives after
// the booking was released for review. Under automatic confirmation the
// booking is confirmed in the same transaction, as at the counter.
func (s *Service) ApplyGatewayPayment(ctx context.Context, e GatewayPaid) (payments.Outcome, error) {
	if s.gateway == nil {
		return "", ErrGatewayUnavailable
	}
	provider := s.gateway.Gateway.Provider()
	session, err := paymentspg.SessionByOrderCode(ctx, s.pool, provider, e.OrderCode)
	if errors.Is(err, postgres.ErrNotFound) {
		return "", fmt.Errorf("order %d: %w", e.OrderCode, ErrUnknownGatewayOrder)
	}
	if err != nil {
		return "", err
	}
	if session.ProviderLinkID != "" && e.LinkID != "" && session.ProviderLinkID != e.LinkID {
		return "", fmt.Errorf("order %d link %s: %w", e.OrderCode, e.LinkID, payments.ErrProviderMismatch)
	}
	var outcome payments.Outcome
	_, err = s.withLedger(ctx, rentals.BookingID(session.BookingRef), func(tx pgx.Tx, b *rentals.Booking, l *payments.Ledger, now time.Time) ([]rentals.Transition, error) {
		linkID := session.ProviderLinkID
		if linkID == "" {
			linkID = e.LinkID
		}
		var err error
		outcome, err = l.ApplyPaymentEvent(payments.PaymentEvent{
			Provider: provider, EventID: "paid:" + linkID, PaymentID: session.PaymentID, ProviderTxnID: linkID,
			Amount: e.Amount, Status: payments.EventSucceeded, OccurredAt: now,
		})
		if err != nil {
			return nil, err
		}
		if err := paymentspg.CloseSession(ctx, tx, session.PaymentID, now); err != nil {
			return nil, err
		}
		if outcome == payments.OutcomeDuplicate || outcome == payments.OutcomeNoChange {
			return nil, nil
		}
		action, reason := "payment.gateway_succeeded", "reference "+e.Reference
		if outcome == payments.OutcomeAppliedNeedsReview {
			action = "payment.gateway_needs_review"
		}
		if err := s.auditMoney(ctx, tx, action, "payment", string(session.PaymentID), string(b.ID), reason, e.Amount, gatewayActor, now); err != nil {
			return nil, err
		}
		if outcome != payments.OutcomeApplied {
			return nil, nil
		}
		return autoConfirm(b, l, now)
	})
	if err != nil {
		return "", err
	}
	if outcome == payments.OutcomeAppliedNeedsReview {
		slog.ErrorContext(ctx, "gateway payment needs review", "payment_id", session.PaymentID, "booking_id", session.BookingRef)
	}
	return outcome, nil
}

// gatewayActor records what the provider reported.
var gatewayActor = identity.SystemActor("payments.gateway")

// giveUpSession stops waiting for a session's payment and closes it. A
// payment that succeeded meanwhile is left as it is.
func (s *Service) giveUpSession(ctx context.Context, session paymentspg.GatewaySession, reason string) error {
	_, err := s.withLedger(ctx, rentals.BookingID(session.BookingRef), func(tx pgx.Tx, _ *rentals.Booking, l *payments.Ledger, now time.Time) ([]rentals.Transition, error) {
		expired, err := l.ExpirePayment(session.PaymentID, now)
		if err != nil && !errors.Is(err, payments.ErrInvalidTransition) {
			return nil, err
		}
		if err := paymentspg.CloseSession(ctx, tx, session.PaymentID, now); err != nil {
			return nil, err
		}
		if !expired {
			return nil, nil
		}
		return nil, s.auditMoney(ctx, tx, "payment.gateway_expired", "payment", string(session.PaymentID), session.BookingRef, reason, money.Zero(money.VND), gatewayActor, now)
	})
	return err
}

// ReconcileGateway asks the provider about the open sessions older than two
// minutes, oldest first (decision D57): a paid link the webhook did not report
// is recorded; a link past its time is cancelled at the provider, then its
// payment given up; a link never created is given up. Safe to repeat: the
// ledger counts each link once and giving up is idempotent. Returns how many
// sessions were closed.
func (s *Service) ReconcileGateway(ctx context.Context, limit int) (int, error) {
	if s.gateway == nil {
		return 0, nil
	}
	g := s.gateway.Gateway
	now := s.now().UTC()
	open, err := paymentspg.SessionsToReconcile(ctx, s.pool, now.Add(-minSessionTime), limit)
	if err != nil {
		return 0, err
	}
	closed := 0
	var errs []error
	for _, session := range open {
		done, err := s.reconcileSession(ctx, g, session, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("session %s: %w", session.PaymentID, err))
		}
		if done {
			closed++
		}
	}
	return closed, errors.Join(errs...)
}

func (s *Service) reconcileSession(ctx context.Context, g Gateway, session paymentspg.GatewaySession, now time.Time) (bool, error) {
	if session.CheckoutURL == "" {
		// The link was never handed to the customer, so it cannot have been
		// paid; cancel it in case the provider created it before a crash.
		_ = g.CancelLink(ctx, session.OrderCode, "not handed to the customer")
		return true, s.giveUpSession(ctx, session, "link never handed out")
	}
	st, err := g.LinkStatus(ctx, session.OrderCode)
	if err != nil {
		return false, err
	}
	switch st.Status {
	case payos.StatusPaid:
		amount, err := money.New(st.Amount, money.VND)
		if err != nil {
			return false, err
		}
		_, err = s.ApplyGatewayPayment(ctx, GatewayPaid{OrderCode: session.OrderCode, LinkID: st.LinkID, Amount: amount, Reference: "reconciliation"})
		return err == nil, err
	case payos.StatusPending, payos.StatusProcessing:
		if now.Before(session.ExpiresAt) {
			return false, nil
		}
		if err := g.CancelLink(ctx, session.OrderCode, "payment time is over"); err != nil {
			return false, fmt.Errorf("cancel link: %w", err) // perhaps paid meanwhile: the next pass reads it again
		}
		return true, s.giveUpSession(ctx, session, "payment time is over")
	case payos.StatusUnderpaid:
		// Part of the money arrived. The ledger cannot take a partial gateway
		// payment, so finance must settle it by hand (record the amount at
		// the counter or transfer it back).
		slog.ErrorContext(ctx, "gateway link underpaid; finance must settle it by hand", "payment_id", session.PaymentID,
			"booking_id", session.BookingRef, "paid", st.AmountPaid, "amount", st.Amount)
		if err := s.giveUpSession(ctx, session, fmt.Sprintf("underpaid: %d of %d received, settle by hand", st.AmountPaid, st.Amount)); err != nil {
			return false, err
		}
		return true, s.auditUnderpaid(ctx, session, st.AmountPaid)
	default: // cancelled, expired, failed
		return true, s.giveUpSession(ctx, session, "link "+strings.ToLower(st.Status))
	}
}

func (s *Service) auditUnderpaid(ctx context.Context, session paymentspg.GatewaySession, paid int64) error {
	amount, err := money.New(paid, money.VND)
	if err != nil {
		return err
	}
	return s.auditMoney(ctx, s.pool, "payment.gateway_underpaid", "payment", string(session.PaymentID), session.BookingRef,
		"part of the amount arrived; record it at the counter or transfer it back", amount, gatewayActor, s.now().UTC())
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
