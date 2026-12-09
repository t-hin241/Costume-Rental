-- T03 (decision D57): hosted checkout on payOS. A session is the provider's
-- payment link for one PENDING gateway payment; the payment row stays the
-- source of truth for the money.
-- payOS order codes are integers up to 2^53 - 1, unique per merchant.
CREATE SEQUENCE gateway_order_codes AS bigint START WITH 100001 MAXVALUE 9007199254740991;

CREATE TABLE gateway_sessions (
    payment_id       text PRIMARY KEY REFERENCES payments (id) DEFERRABLE INITIALLY DEFERRED,
    booking_id       text NOT NULL REFERENCES payment_ledgers (booking_id),
    provider         text NOT NULL CHECK (provider <> ''),
    order_code       bigint NOT NULL UNIQUE CHECK (order_code > 0 AND order_code <= 9007199254740991),
    purpose          text NOT NULL CHECK (purpose IN ('RESERVATION', 'FULL')),
    channel          text NOT NULL CHECK (channel <> ''),
    -- Empty until the provider has created the link (the call happens after
    -- the transaction that created the payment commits).
    checkout_url     text NOT NULL DEFAULT '',
    provider_link_id text,
    expires_at       timestamptz NOT NULL,
    created_at       timestamptz NOT NULL,
    -- Set once the provider's link is settled: paid, cancelled or given up.
    closed_at        timestamptz,
    CHECK (expires_at > created_at)
);
CREATE INDEX gateway_sessions_open ON gateway_sessions (created_at) WHERE closed_at IS NULL;
CREATE INDEX gateway_sessions_by_booking ON gateway_sessions (booking_id, purpose) WHERE closed_at IS NULL;
