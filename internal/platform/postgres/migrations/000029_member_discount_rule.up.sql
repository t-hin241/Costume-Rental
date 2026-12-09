-- T13 (decision D60): a member discount applies to customers who completed at
-- least min_completed_bookings bookings. The customer segment it replaces was
-- never defined, so no member discount could apply; eligible_segment stays,
-- unused, so the version still running during a deploy keeps working (drop it
-- in a later migration).
ALTER TABLE promotion_campaigns ADD COLUMN min_completed_bookings integer NOT NULL DEFAULT 0;
ALTER TABLE promotion_campaigns ADD CONSTRAINT promotion_campaigns_member_rule
    CHECK (min_completed_bookings BETWEEN 0 AND 1000 AND (type = 'MEMBER_DISCOUNT' OR min_completed_bookings = 0));
-- Bookings counted per customer and status when pricing.
CREATE INDEX IF NOT EXISTS bookings_completed_by_customer ON bookings (customer_id) WHERE status = 'COMPLETED';
