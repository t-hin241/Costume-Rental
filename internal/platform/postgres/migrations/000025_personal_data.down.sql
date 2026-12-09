ALTER TABLE policy_documents DROP CONSTRAINT policy_documents_kind_check;
ALTER TABLE policy_documents ADD CONSTRAINT policy_documents_kind_check
    CHECK (kind IN ('RENTAL', 'INVENTORY_ALLOCATION', 'PERMISSION_MATRIX', 'PAYMENT_APPROVAL', 'DELIVERY_AREA'));
ALTER TABLE bookings DROP CONSTRAINT IF EXISTS bookings_terms_accepted;
ALTER TABLE bookings DROP COLUMN IF EXISTS terms_accepted_at;
ALTER TABLE bookings DROP COLUMN IF EXISTS terms_version;
DROP TABLE IF EXISTS account_closure_requests;
ALTER TABLE users DROP CONSTRAINT users_status_check;
ALTER TABLE users ADD CONSTRAINT users_status_check CHECK (status IN ('ACTIVE', 'LOCKED'));
