-- Time a late delivery still needs on an in-use allocation when another
-- booking holds it (decision D42, T02). It blocks new bookings and marks the
-- booking in the way as endangered until the asset is back. The conflict
-- scan reads in-use allocations through allocations_in_use (000005).
ALTER TABLE allocations ADD COLUMN needed_until timestamptz;
ALTER TABLE allocations ADD CONSTRAINT allocations_needed_after_block
    CHECK (needed_until IS NULL OR needed_until > blocked_until);

-- Staff notes on reaching a customer about a late return or a booking it
-- endangers (T02). Staff only; the note text is free text and may hold
-- personal data, so it is never copied into audit_events.
CREATE TABLE booking_contact_notes (
    id         text PRIMARY KEY,
    booking_id text NOT NULL REFERENCES bookings (id),
    outcome    text NOT NULL CHECK (outcome IN ('REACHED', 'UNREACHABLE')),
    note       text NOT NULL DEFAULT '',
    actor_id   text NOT NULL,
    at         timestamptz NOT NULL
);
CREATE INDEX booking_contact_notes_of_booking ON booking_contact_notes (booking_id, at DESC);
