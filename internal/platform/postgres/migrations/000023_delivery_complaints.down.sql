DROP TABLE IF EXISTS evidence_files;
DROP INDEX IF EXISTS delivery_complaints_open;
ALTER TABLE delivery_complaints DROP CONSTRAINT IF EXISTS delivery_complaints_evidence_count;
DROP INDEX IF EXISTS delivery_tasks_one_open_complaint_leg;
DROP INDEX IF EXISTS delivery_tasks_one_open_leg;
CREATE UNIQUE INDEX delivery_tasks_one_open_leg ON delivery_tasks (booking_id, direction)
    WHERE status NOT IN ('CANCELLED', 'CLOSED_UNFULFILLED');
ALTER TABLE delivery_tasks DROP COLUMN IF EXISTS complaint_id;
