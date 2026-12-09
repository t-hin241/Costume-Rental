-- T09 (decision D54): counter staff place bookings for walk-in customers.
-- As in 000016 and 000019, a new matrix version is built from the active one:
-- rental_staff and admin gain booking.create_any and nothing else changes,
-- including in a matrix an admin published. The customer role never gets it
-- (identity.PermissionMatrix.Validate).
INSERT INTO policy_documents (kind, version, document, created_at, created_by_kind, created_by_id)
SELECT kind, 'reference-2026-12-09',
    (SELECT jsonb_object_agg(role, CASE WHEN role IN ('rental_staff', 'admin') THEN
            (SELECT jsonb_agg(p ORDER BY p COLLATE "C") FROM (SELECT DISTINCT p
             FROM jsonb_array_elements_text(perms || '["booking.create_any"]'::jsonb) AS added (p)) d)
        ELSE perms END)
     FROM jsonb_each(document) AS roles (role, perms)),
    now(), 'system', 'migration-000026'
FROM policy_documents WHERE kind = 'PERMISSION_MATRIX' AND active;

UPDATE policy_documents SET active = false WHERE kind = 'PERMISSION_MATRIX' AND active;
UPDATE policy_documents SET active = true WHERE kind = 'PERMISSION_MATRIX' AND version = 'reference-2026-12-09';
