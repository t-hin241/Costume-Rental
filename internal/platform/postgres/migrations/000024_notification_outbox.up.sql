-- Transactional outbox for email (T06). A message is written in the same
-- transaction as the business change it reports, so a rollback leaves no
-- message and a commit exactly one; a background dispatcher sends it.
CREATE TABLE notification_outbox (
    id              text PRIMARY KEY,
    -- One message per key: reminders use a key per booking and milestone,
    -- so a job running twice queues nothing new.
    dedupe_key      text NOT NULL UNIQUE,
    kind            text NOT NULL,
    -- Recipient, subject and body, sealed with the server key (they may hold
    -- an account link token and personal data); cleared once the message is
    -- sent or given up.
    payload         bytea,
    status          text NOT NULL CHECK (status IN ('PENDING', 'SENT', 'FAILED')),
    attempts        integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz NOT NULL,
    created_at      timestamptz NOT NULL,
    finished_at     timestamptz,
    last_error      text NOT NULL DEFAULT '',
    CHECK ((status = 'PENDING') = (finished_at IS NULL)),
    CHECK (status = 'PENDING' OR payload IS NULL)
);
CREATE INDEX notification_outbox_due ON notification_outbox (next_attempt_at, id) WHERE status = 'PENDING';
CREATE INDEX notification_outbox_finished ON notification_outbox (finished_at) WHERE status <> 'PENDING';
