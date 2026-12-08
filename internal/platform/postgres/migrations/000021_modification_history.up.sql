-- Change requests are now listed per booking (history of a booking's
-- modifications), newest first.
CREATE INDEX booking_modifications_of_booking ON booking_modifications (booking_id, created_at DESC);
