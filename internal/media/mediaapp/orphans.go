package mediaapp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/audit"
	"webee_rentor/internal/audit/auditpg"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/media"
	"webee_rentor/internal/platform/postgres"
)

// Swept counts the files one orphan sweep deleted.
type Swept struct {
	Images   int
	Evidence int
}

// references is every stored text that may name an uploaded file: catalog
// images of items and bundles at any status (an archived product keeps its
// pictures) and of categories, complaint photos, and the evidence staff
// write on inspections, fees, deductions and delivery records, where a name
// may have been pasted. A name anywhere in them counts as used.
const references = `
	SELECT images::text FROM catalog_items
	UNION ALL SELECT images::text FROM bundles
	UNION ALL SELECT image::text FROM catalog_categories WHERE image IS NOT NULL
	UNION ALL SELECT evidence::text FROM delivery_complaints WHERE evidence <> '{}'
	UNION ALL SELECT evidence::text FROM fee_assessments WHERE evidence <> '{}'
	UNION ALL SELECT evidence::text FROM ledger_charges WHERE evidence <> '{}'
	UNION ALL SELECT evidence::text FROM security_deductions WHERE evidence <> '{}'
	UNION ALL SELECT evidence FROM delivery_attempts WHERE evidence <> ''
	UNION ALL SELECT evidence FROM delivery_events WHERE evidence <> ''
	UNION ALL SELECT finding::text FROM booking_items WHERE finding IS NOT NULL`

// storedName finds our file names inside a text, whatever host or path
// precedes them.
var storedName = regexp.MustCompile(`[0-9a-f-]{36}\.(?:jpg|png|webp)`)

// usedNames reads every name the references hold.
func usedNames(ctx context.Context, q postgres.Querier) (map[string]bool, error) {
	rows, err := q.Query(ctx, references)
	if err != nil {
		return nil, fmt.Errorf("media references: %w", err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("media references: %w", err)
	}
	used := map[string]bool{}
	for _, t := range texts {
		for _, n := range storedName.FindAllString(t, -1) {
			used[n] = true
		}
	}
	return used, nil
}

// fileUsed asks the references about one file again, just before it goes: a
// product or record saved since usedNames may have taken it.
func fileUsed(ctx context.Context, q postgres.Querier, name string) (bool, error) {
	var used bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM (`+references+`) r (t) WHERE strpos(r.t, $1) > 0)`, name).Scan(&used); err != nil {
		return false, fmt.Errorf("media file %s in use: %w", name, err)
	}
	return used, nil
}

// SweepOrphans deletes, at most limit at a time, uploaded files nothing uses
// that are older than media.OrphanGrace (decision D55): product images and
// complaint photos whose name no reference holds. A pass that deletes
// anything writes one audit event with the counts. Safe to repeat; files
// already gone are not counted twice.
func (s *Service) SweepOrphans(ctx context.Context, limit int) (Swept, error) {
	now := s.now().UTC()
	before := media.OrphanBefore(now)
	var res Swept
	var err error
	res.Images, err = s.sweepImages(ctx, before, limit)
	if err == nil && s.evidence != nil && res.Images < limit {
		res.Evidence, err = s.sweepEvidence(ctx, before, limit-res.Images)
	}
	if res.Images+res.Evidence == 0 {
		return res, err
	}
	// The files are gone whatever happened to the request: record it.
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	aerr := auditpg.Append(auditCtx, s.pool, audit.Event{
		ID: s.newID(), OccurredAt: now, Actor: identity.SystemActor("media-cleanup"), Action: "media.orphans_purged",
		ResourceType: "media_file", ResourceID: "orphans", Result: audit.ResultSuccess, Reason: "decision D55",
		References: map[string]string{
			"images": strconv.Itoa(res.Images), "evidence": strconv.Itoa(res.Evidence),
			"uploaded_before": before.Format(time.RFC3339),
		},
	})
	return res, errors.Join(err, aerr)
}

// candidates are the stored files of a store older than before.
func candidates(ctx context.Context, store media.Store, before time.Time) ([]string, error) {
	entries, err := store.List(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if _, ok := media.FormatOf(e.Name); ok && e.ModTime.Before(before) {
			names = append(names, e.Name)
		}
	}
	return names, nil
}

func (s *Service) sweepImages(ctx context.Context, before time.Time, limit int) (int, error) {
	names, err := candidates(ctx, s.store, before)
	if err != nil || len(names) == 0 {
		return 0, err
	}
	used, err := usedNames(ctx, s.pool)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, name := range names {
		if n >= limit {
			break
		}
		if used[name] {
			continue
		}
		if inUse, err := fileUsed(ctx, s.pool, name); err != nil || inUse {
			if err != nil {
				return n, err
			}
			continue
		}
		if err := s.store.Delete(ctx, name); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// sweepEvidence deletes complaint photos nothing holds: the row, if any,
// then the file. A file without a row is left from an upload whose row was
// never written; being older than the grace period, it is not one on its way.
func (s *Service) sweepEvidence(ctx context.Context, before time.Time, limit int) (int, error) {
	names, err := candidates(ctx, s.evidence, before)
	if err != nil || len(names) == 0 {
		return 0, err
	}
	used, err := usedNames(ctx, s.pool)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, name := range names {
		if n >= limit {
			break
		}
		if used[name] {
			continue
		}
		free, err := s.dropEvidenceRow(ctx, name)
		if err != nil {
			return n, err
		}
		if !free {
			continue
		}
		if err := s.evidence.Delete(ctx, name); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// dropEvidenceRow deletes the row of a photo nothing uses, deciding again
// under the row lock: a complaint being saved holds the row (FOR SHARE), so
// this waits for it and then, in a statement of its own, sees the complaint.
// True when the file may go: no row, or its row deleted.
func (s *Service) dropEvidenceRow(ctx context.Context, name string) (bool, error) {
	free := false
	err := postgres.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		free = false
		var locked string
		err := tx.QueryRow(ctx, `SELECT name FROM evidence_files WHERE name = $1 FOR UPDATE`, name).Scan(&locked)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if used, err := fileUsed(ctx, tx, name); err != nil || used {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM evidence_files WHERE name = $1`, name); err != nil {
			return err
		}
		free = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("drop evidence %s: %w", name, err)
	}
	return free, nil
}

// Scrubbed counts the files ScrubStore looked at.
type Scrubbed struct {
	Checked int
	Changed int
	// Failed lists files that are not a readable image of their format;
	// they are left as they are.
	Failed []string
}

// scrubMaxBytes bounds one file read by ScrubStore, far above any upload.
const scrubMaxBytes = 256 << 20

// ScrubStore removes the metadata of every stored image of a store, for
// files uploaded before uploads did it (decision D55). Files already clean
// are not rewritten, so it is safe to run again. A rewritten file gets a new
// modification time, which only delays the orphan sweep for it.
func ScrubStore(ctx context.Context, store media.Store) (Scrubbed, error) {
	var res Scrubbed
	entries, err := store.List(ctx)
	if err != nil {
		return res, err
	}
	for _, e := range entries {
		format, ok := media.FormatOf(e.Name)
		if !ok {
			continue
		}
		res.Checked++
		data, err := readStored(ctx, store, e.Name)
		if errors.Is(err, media.ErrNotFound) {
			continue
		}
		if err != nil {
			return res, err
		}
		clean, err := media.StripMetadata(data, format)
		if err != nil {
			res.Failed = append(res.Failed, e.Name)
			continue
		}
		if bytes.Equal(clean, data) {
			continue
		}
		if err := store.Put(ctx, e.Name, clean); err != nil {
			return res, err
		}
		res.Changed++
	}
	return res, nil
}

func readStored(ctx context.Context, store media.Store, name string) ([]byte, error) {
	f, err := store.Open(ctx, name)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, scrubMaxBytes))
	if err := errors.Join(err, f.Close()); err != nil {
		return nil, fmt.Errorf("read media file %s: %w", name, err)
	}
	return data, nil
}
