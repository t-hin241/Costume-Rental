-- Personal data rights (T08, decision D50).

-- A customer's account can be closed at their request: login is refused for
-- good and the personal data is erased; bookings, money and audit stay.
ALTER TABLE users DROP CONSTRAINT users_status_check;
ALTER TABLE users ADD CONSTRAINT users_status_check CHECK (status IN ('ACTIVE', 'LOCKED', 'CLOSED'));

-- A customer's request to close their account, decided by an admin.
CREATE TABLE account_closure_requests (
    id           text PRIMARY KEY,
    user_id      text NOT NULL REFERENCES users (id),
    status       text NOT NULL CHECK (status IN ('REQUESTED', 'CANCELLED', 'COMPLETED', 'REJECTED')),
    requested_at timestamptz NOT NULL,
    decided_at   timestamptz,
    decided_by   text,
    note         text NOT NULL DEFAULT '',
    CHECK ((status = 'REQUESTED') = (decided_at IS NULL))
);
-- One open request per customer.
CREATE UNIQUE INDEX account_closure_requests_open ON account_closure_requests (user_id) WHERE status = 'REQUESTED';
CREATE INDEX account_closure_requests_queue ON account_closure_requests (requested_at) WHERE status = 'REQUESTED';

-- Which rental terms the customer accepted when booking, and when.
ALTER TABLE bookings ADD COLUMN terms_version text;
ALTER TABLE bookings ADD COLUMN terms_accepted_at timestamptz;
ALTER TABLE bookings ADD CONSTRAINT bookings_terms_accepted CHECK ((terms_version IS NULL) = (terms_accepted_at IS NULL));

-- Rental terms the store publishes as immutable versions, one active.
ALTER TABLE policy_documents DROP CONSTRAINT policy_documents_kind_check;
ALTER TABLE policy_documents ADD CONSTRAINT policy_documents_kind_check
    CHECK (kind IN ('RENTAL', 'INVENTORY_ALLOCATION', 'PERMISSION_MATRIX', 'PAYMENT_APPROVAL', 'DELIVERY_AREA', 'TERMS'));
