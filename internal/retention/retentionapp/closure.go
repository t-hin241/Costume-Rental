package retentionapp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/audit"
	"webee_rentor/internal/audit/auditpg"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/identity/identitypg"
	"webee_rentor/internal/media"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals/rentalspg"
	"webee_rentor/internal/retention"
	"webee_rentor/internal/retention/retentionpg"
)

// WithEvidence lets erasure delete the customer's complaint photos from the
// private store (decision D50).
func WithEvidence(store media.Store) Option { return func(s *Service) { s.evidence = store } }

// erasure is what erasing a customer's personal data changed.
type erasure struct {
	addresses int64
	photos    []string
}

// erase deletes a customer's personal data, in the caller's transaction and
// under the customer's lock (D39, D50): the profile, the recipient details
// of their shipments, staff contact notes about their bookings, and their
// complaint texts and photos. Bookings, money, audit and the email stay.
func erase(ctx context.Context, tx pgx.Tx, user identity.UserID) (erasure, error) {
	if err := retentionpg.DeleteProfile(ctx, tx, user); err != nil {
		return erasure{}, err
	}
	n, err := retentionpg.MaskDeliveryAddresses(ctx, tx, user)
	if err != nil {
		return erasure{}, err
	}
	photos, err := retentionpg.ClearCustomerNotes(ctx, tx, user)
	if err != nil {
		return erasure{}, err
	}
	return erasure{addresses: n, photos: photos}, nil
}

// deletePhotos removes erased photo files once their rows are gone. A file
// that stays is unreachable (no row names it) and is only logged.
func (s *Service) deletePhotos(ctx context.Context, names []string) {
	if s.evidence == nil {
		return
	}
	for _, n := range names {
		if err := s.evidence.Delete(context.WithoutCancel(ctx), n); err != nil && !errors.Is(err, media.ErrNotFound) {
			slog.ErrorContext(ctx, "erased complaint photo not deleted", "name", n, "error", err)
		}
	}
}

func (e erasure) refs() map[string]string {
	return map[string]string{"addresses_masked": fmt.Sprint(e.addresses), "photos_deleted": fmt.Sprint(len(e.photos))}
}

// ClosureState is what a customer sees about closing their account: their
// latest request and what would block a new one now.
type ClosureState struct {
	Request  *retention.ClosureRequest
	Blockers []retention.Blocker
}

// MyClosure reads the customer's closure state.
func (s *Service) MyClosure(ctx context.Context, p identity.Principal) (ClosureState, error) {
	if err := p.Require(identity.PermBookingReadOwn); err != nil {
		return ClosureState{}, err
	}
	r, err := retentionpg.AccountOf(ctx, s.pool, p.UserID)
	if err != nil {
		return ClosureState{}, err
	}
	f, err := factsOf(ctx, s.pool, r)
	if err != nil {
		return ClosureState{}, err
	}
	latest, err := retentionpg.LatestClosure(ctx, s.pool, p.UserID)
	if err != nil {
		return ClosureState{}, err
	}
	return ClosureState{Request: latest, Blockers: f.ClosureBlockers()}, nil
}

// RequestClosure records the customer's request to close their account,
// unless something still keeps it (D50). Taken under the customer's lock, so
// a booking placed at the same moment is seen.
func (s *Service) RequestClosure(ctx context.Context, p identity.Principal) (retention.ClosureRequest, error) {
	if err := p.Require(identity.PermBookingReadOwn); err != nil {
		return retention.ClosureRequest{}, err
	}
	var out retention.ClosureRequest
	err := postgres.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := rentalspg.LockCustomerHolds(ctx, tx, p.UserID); err != nil {
			return err
		}
		r, err := retentionpg.AccountOf(ctx, tx, p.UserID)
		if err != nil {
			return err
		}
		f, err := factsOf(ctx, tx, r)
		if err != nil {
			return err
		}
		now := s.now().UTC()
		c, err := retention.RequestClosure(s.newID(), p, f, now)
		if err != nil {
			return err
		}
		if err := retentionpg.InsertClosure(ctx, tx, c); err != nil {
			return err
		}
		out = c
		return auditpg.Append(ctx, tx, audit.Event{
			ID: s.newID(), OccurredAt: now, Actor: p.Actor(), Action: "customer.closure_requested", ResourceType: "user",
			ResourceID: string(p.UserID), Result: audit.ResultSuccess, References: map[string]string{"request_id": c.ID},
		})
	})
	if err != nil {
		return retention.ClosureRequest{}, fmt.Errorf("request account closure: %w", err)
	}
	return out, nil
}

// CancelClosure withdraws the customer's open request.
func (s *Service) CancelClosure(ctx context.Context, p identity.Principal) error {
	err := postgres.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		latest, err := retentionpg.LatestClosure(ctx, tx, p.UserID)
		if err != nil {
			return err
		}
		if latest == nil {
			return fmt.Errorf("closure request: %w", postgres.ErrNotFound)
		}
		c, err := retentionpg.LoadClosure(ctx, tx, latest.ID, true)
		if err != nil {
			return err
		}
		now := s.now().UTC()
		if err := c.Cancel(p, now); err != nil {
			return err
		}
		if err := retentionpg.SaveClosure(ctx, tx, c); err != nil {
			return err
		}
		return auditpg.Append(ctx, tx, audit.Event{
			ID: s.newID(), OccurredAt: now, Actor: p.Actor(), Action: "customer.closure_cancelled", ResourceType: "user",
			ResourceID: string(p.UserID), Result: audit.ResultSuccess, References: map[string]string{"request_id": c.ID},
		})
	})
	if err != nil {
		return fmt.Errorf("cancel account closure: %w", err)
	}
	return nil
}

// ClosureReview is an open request with the account and what blocks it now.
type ClosureReview struct {
	retention.ClosureRequest
	Contact  identity.Contact
	Blockers []retention.Blocker
}

// maxClosures bounds the review list.
const maxClosures = 200

// ClosureRequests lists the requests waiting for an admin.
func (s *Service) ClosureRequests(ctx context.Context, p identity.Principal) ([]ClosureReview, error) {
	if err := p.Require(identity.PermCustomerProfileErase); err != nil {
		return nil, err
	}
	open, err := retentionpg.OpenClosures(ctx, s.pool, maxClosures)
	if err != nil {
		return nil, err
	}
	out := make([]ClosureReview, len(open))
	for i, c := range open {
		r, err := retentionpg.AccountOf(ctx, s.pool, c.UserID)
		if err != nil {
			return nil, err
		}
		f, err := factsOf(ctx, s.pool, r)
		if err != nil {
			return nil, err
		}
		out[i] = ClosureReview{ClosureRequest: c, Contact: r.Contact, Blockers: f.ClosureBlockers()}
	}
	return out, nil
}

// CompleteClosure closes the account and erases the customer's personal data
// in one transaction (D50): login is refused for good, sessions end, and the
// profile, shipment recipient details, contact notes and complaint photos
// go. Bookings, money, audit and the email stay.
func (s *Service) CompleteClosure(ctx context.Context, p identity.Principal, id, reason string) error {
	if err := p.Require(identity.PermCustomerProfileErase); err != nil {
		return err
	}
	peek, err := retentionpg.LoadClosure(ctx, s.pool, id, false)
	if err != nil {
		return err
	}
	var done erasure
	err = postgres.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		// The customer's lock first, as placing a booking does, then the
		// request and the account.
		if err := rentalspg.LockCustomerHolds(ctx, tx, peek.UserID); err != nil {
			return err
		}
		c, err := retentionpg.LoadClosure(ctx, tx, id, true)
		if err != nil {
			return err
		}
		r, err := retentionpg.AccountOf(ctx, tx, c.UserID)
		if err != nil {
			return err
		}
		f, err := factsOf(ctx, tx, r)
		if err != nil {
			return err
		}
		now := s.now().UTC()
		if err := c.Complete(p, f, reason, now); err != nil {
			return err
		}
		before, err := identitypg.LoadUser(ctx, tx, c.UserID, true)
		if err != nil {
			return err
		}
		after := before
		change, err := after.Close(p, reason, now)
		if err != nil {
			return err
		}
		if err := identitypg.SaveAccess(ctx, tx, before, after, p.Actor(), now); err != nil {
			return err
		}
		revoked := int64(0)
		if change.RevokeSessions {
			if revoked, err = identitypg.RevokeUserSessions(ctx, tx, c.UserID, "", identity.RevokeAccessChange, now); err != nil {
				return err
			}
		}
		if done, err = erase(ctx, tx, c.UserID); err != nil {
			return err
		}
		if err := retentionpg.SaveClosure(ctx, tx, c); err != nil {
			return err
		}
		refs := done.refs()
		refs["request_id"], refs["sessions_revoked"] = c.ID, fmt.Sprint(revoked)
		return auditpg.Append(ctx, tx, audit.Event{
			ID: s.newID(), OccurredAt: now, Actor: p.Actor(), Action: "customer.account_closed", ResourceType: "user",
			ResourceID: string(c.UserID), Result: audit.ResultSuccess, Reason: strings.TrimSpace(reason), References: refs,
			Changes: map[string]audit.Change{"status": {From: string(before.Status), To: string(after.Status)}},
		})
	})
	if err != nil {
		return fmt.Errorf("close account: %w", err)
	}
	s.deletePhotos(ctx, done.photos)
	return nil
}

// RejectClosure turns a request down with a reason the customer sees.
func (s *Service) RejectClosure(ctx context.Context, p identity.Principal, id, reason string) error {
	if err := p.Require(identity.PermCustomerProfileErase); err != nil {
		return err
	}
	err := postgres.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		c, err := retentionpg.LoadClosure(ctx, tx, id, true)
		if err != nil {
			return err
		}
		now := s.now().UTC()
		if err := c.Reject(p, reason, now); err != nil {
			return err
		}
		if err := retentionpg.SaveClosure(ctx, tx, c); err != nil {
			return err
		}
		return auditpg.Append(ctx, tx, audit.Event{
			ID: s.newID(), OccurredAt: now, Actor: p.Actor(), Action: "customer.closure_rejected", ResourceType: "user",
			ResourceID: string(c.UserID), Result: audit.ResultSuccess, Reason: c.Note, References: map[string]string{"request_id": c.ID},
		})
	})
	if err != nil {
		return fmt.Errorf("reject account closure: %w", err)
	}
	return nil
}

// RecordExport audits a customer downloading their own data (D50).
func (s *Service) RecordExport(ctx context.Context, p identity.Principal, bookings int) error {
	return auditpg.Append(ctx, s.pool, audit.Event{
		ID: s.newID(), OccurredAt: s.now().UTC(), Actor: p.Actor(), Action: "customer.data_exported", ResourceType: "user",
		ResourceID: string(p.UserID), Result: audit.ResultSuccess, References: map[string]string{"bookings": fmt.Sprint(bookings)},
	})
}
