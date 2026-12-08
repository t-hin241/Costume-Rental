DROP TABLE IF EXISTS booking_contact_notes;
ALTER TABLE allocations DROP CONSTRAINT IF EXISTS allocations_needed_after_block;
ALTER TABLE allocations DROP COLUMN IF EXISTS needed_until;
