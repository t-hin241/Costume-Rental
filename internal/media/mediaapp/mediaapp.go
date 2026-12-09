// Package mediaapp runs the media use cases: staff with catalog.manage upload
// product images and anyone may read them, as they read the catalog.
// Evidence photos (delivery complaints) are private: they live in their own
// store, which the public route cannot reach, and each read checks who asks.
package mediaapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"webee_rentor/internal/audit"
	"webee_rentor/internal/audit/auditpg"
	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/media"
	"webee_rentor/internal/platform/ids"
	"webee_rentor/internal/platform/postgres"
)

// Service holds the dependencies of the media use cases.
type Service struct {
	pool     *pgxpool.Pool
	store    media.Store
	evidence media.Store
	maxBytes int64
	now      func() time.Time
	newID    func() string
}

// Option configures the service.
type Option func(*Service)

// WithEvidence keeps private evidence photos in store, apart from the public
// images. Without it evidence uploads are refused.
func WithEvidence(store media.Store) Option { return func(s *Service) { s.evidence = store } }

// WithClock replaces time.Now, for tests.
func WithClock(now func() time.Time) Option { return func(s *Service) { s.now = now } }

// New builds the service. maxBytes limits one upload.
func New(pool *pgxpool.Pool, store media.Store, maxBytes int64, opts ...Option) *Service {
	s := &Service{pool: pool, store: store, maxBytes: maxBytes, now: time.Now, newID: ids.New}
	for _, o := range opts {
		o(s)
	}
	return s
}

// ErrEvidenceUnavailable: the server has no private store configured.
var ErrEvidenceUnavailable = domainerr.New(domainerr.KindInvalidState, "media.evidence_unavailable", "evidence uploads are not available")

// Uploaded is a stored image.
type Uploaded struct {
	Name        string
	ContentType string
	Size        int
}

// UploadImage stores an image read from body. The permission is checked first,
// so a body is only read for someone who may upload.
func (s *Service) UploadImage(ctx context.Context, p identity.Principal, body io.Reader) (Uploaded, error) {
	if err := p.Require(identity.PermCatalogManage); err != nil {
		return Uploaded{}, err
	}
	data, format, err := s.readImage(body)
	if err != nil {
		return Uploaded{}, err
	}
	name := media.FileName(s.newID(), format)
	if err := s.store.Put(ctx, name, data); err != nil {
		return Uploaded{}, err
	}
	err = auditpg.Append(ctx, s.pool, audit.Event{
		ID: s.newID(), OccurredAt: s.now().UTC(), Actor: p.Actor(), Action: "media.image_uploaded", ResourceType: "media_file",
		ResourceID: name, Result: audit.ResultSuccess,
	})
	if err != nil {
		// The request may have run out of time; the file must still go.
		return Uploaded{}, errors.Join(err, s.store.Delete(context.WithoutCancel(ctx), name))
	}
	return Uploaded{Name: name, ContentType: format.ContentType, Size: len(data)}, nil
}

func (s *Service) readImage(body io.Reader) ([]byte, media.Format, error) {
	data, err := io.ReadAll(io.LimitReader(body, s.maxBytes+1))
	if err != nil {
		return nil, media.Format{}, fmt.Errorf("read upload: %w", err)
	}
	if int64(len(data)) > s.maxBytes {
		return nil, media.Format{}, media.ErrFileTooLarge
	}
	format, err := media.DetectImage(data)
	if err != nil {
		return nil, media.Format{}, err
	}
	// Nothing about where or when the picture was taken is kept (D55).
	data, err = media.StripMetadata(data, format)
	if err != nil {
		return nil, media.Format{}, err
	}
	// What is stored must still be a picture of the same format.
	if f, err := media.DetectImage(data); err != nil || f != format {
		return nil, media.Format{}, media.ErrUnsupportedImage
	}
	return data, format, nil
}

// UploadEvidence stores a private photo for a delivery complaint. A customer
// (complaint.create_own) or delivery staff may upload; the file is recorded
// with its uploader, who alone may attach it to a complaint.
func (s *Service) UploadEvidence(ctx context.Context, p identity.Principal, body io.Reader) (Uploaded, error) {
	if !p.Can(identity.PermComplaintCreateOwn) && !p.Can(identity.PermDeliveryManage) {
		return Uploaded{}, p.Require(identity.PermComplaintCreateOwn)
	}
	if s.evidence == nil {
		return Uploaded{}, ErrEvidenceUnavailable
	}
	data, format, err := s.readImage(body)
	if err != nil {
		return Uploaded{}, err
	}
	name := media.FileName(s.newID(), format)
	if err := s.evidence.Put(ctx, name, data); err != nil {
		return Uploaded{}, err
	}
	now := s.now().UTC()
	err = postgres.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO evidence_files (name, uploaded_by, uploaded_at, size_bytes) VALUES ($1, $2, $3, $4)`,
			name, p.UserID, now, len(data)); err != nil {
			return fmt.Errorf("record evidence %s: %w", name, err)
		}
		return auditpg.Append(ctx, tx, audit.Event{
			ID: s.newID(), OccurredAt: now, Actor: p.Actor(), Action: "media.evidence_uploaded", ResourceType: "evidence_file",
			ResourceID: name, Result: audit.ResultSuccess,
		})
	})
	if err != nil {
		return Uploaded{}, errors.Join(err, s.evidence.Delete(context.WithoutCancel(ctx), name))
	}
	return Uploaded{Name: name, ContentType: format.ContentType, Size: len(data)}, nil
}

// OpenEvidence reads a private photo for its uploader, the customer of a
// booking with a complaint that uses it, or delivery staff. Anyone else is
// told it does not exist, so names cannot be probed.
func (s *Service) OpenEvidence(ctx context.Context, p identity.Principal, name string) (media.File, media.Format, error) {
	format, ok := media.FormatOf(name)
	if !ok || s.evidence == nil {
		return media.File{}, media.Format{}, media.ErrNotFound
	}
	var allowed bool
	err := s.pool.QueryRow(ctx, `
		SELECT $3 OR f.uploaded_by = $2 OR EXISTS (
			SELECT 1 FROM delivery_complaints c JOIN bookings b ON b.id = c.booking_id
			WHERE f.name = ANY(c.evidence) AND b.customer_id = $2)
		FROM evidence_files f WHERE f.name = $1`, name, p.UserID, p.Can(identity.PermDeliveryManage)).Scan(&allowed)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !allowed) {
		return media.File{}, media.Format{}, media.ErrNotFound
	}
	if err != nil {
		return media.File{}, media.Format{}, fmt.Errorf("evidence %s: %w", name, err)
	}
	f, err := s.evidence.Open(ctx, name)
	if err != nil {
		return media.File{}, media.Format{}, err
	}
	return f, format, nil
}

// Open reads a stored image. A name that is not one of ours is simply not found.
func (s *Service) Open(ctx context.Context, name string) (media.File, media.Format, error) {
	format, ok := media.FormatOf(name)
	if !ok {
		return media.File{}, media.Format{}, media.ErrNotFound
	}
	f, err := s.store.Open(ctx, name)
	if err != nil {
		return media.File{}, media.Format{}, err
	}
	return f, format, nil
}
