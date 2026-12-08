-- Delivery complaints go live (decision D20, T04).

-- A replacement (OUTBOUND) or a collection of wrong or damaged items
-- (RETURN) for an accepted complaint. These are not the booking's own legs:
-- the one-open-leg rule applies to the booking's legs and, separately, to
-- each complaint.
ALTER TABLE delivery_tasks ADD COLUMN complaint_id text REFERENCES delivery_complaints (id);
DROP INDEX delivery_tasks_one_open_leg;
CREATE UNIQUE INDEX delivery_tasks_one_open_leg ON delivery_tasks (booking_id, direction)
    WHERE status NOT IN ('CANCELLED', 'CLOSED_UNFULFILLED') AND complaint_id IS NULL;
CREATE UNIQUE INDEX delivery_tasks_one_open_complaint_leg ON delivery_tasks (complaint_id, direction)
    WHERE status NOT IN ('CANCELLED', 'CLOSED_UNFULFILLED') AND complaint_id IS NOT NULL;

-- At most five photos per complaint (T04).
ALTER TABLE delivery_complaints ADD CONSTRAINT delivery_complaints_evidence_count CHECK (cardinality(evidence) <= 5);
CREATE INDEX delivery_complaints_open ON delivery_complaints (raised_at) WHERE status IN ('OPEN', 'ACCEPTED');

-- Private evidence photos: who uploaded each file. The bytes live in a
-- private folder the public media route cannot reach; reading a file checks
-- the uploader, the booking owner of a complaint that uses it, or staff.
CREATE TABLE evidence_files (
    name        text PRIMARY KEY,
    uploaded_by text NOT NULL REFERENCES users (id),
    uploaded_at timestamptz NOT NULL,
    size_bytes  integer NOT NULL CHECK (size_bytes > 0)
);
CREATE INDEX evidence_files_by_uploader ON evidence_files (uploaded_by, uploaded_at);
