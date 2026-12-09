-- T12 (decision D58): charge.create, charge.reverse, deduction.create and
-- deduction.approve were granted but checked nowhere: fees go through fee.*,
-- and security deposit deductions only follow approved fees. As in 000026, a
-- new matrix version is built from the active one (an admin's own matrix
-- included) without the four permissions; nothing else changes. Older
-- versions keep them as history.
INSERT INTO policy_documents (kind, version, document, created_at, created_by_kind, created_by_id)
SELECT kind, 'reference-2026-12-09.2',
    (SELECT jsonb_object_agg(role,
            coalesce((SELECT jsonb_agg(p ORDER BY p COLLATE "C") FROM jsonb_array_elements_text(perms) AS e (p)
                      WHERE p NOT IN ('charge.create', 'charge.reverse', 'deduction.create', 'deduction.approve')), '[]'::jsonb))
     FROM jsonb_each(document) AS roles (role, perms)),
    now(), 'system', 'migration-000028'
FROM policy_documents WHERE kind = 'PERMISSION_MATRIX' AND active;

UPDATE policy_documents SET active = false WHERE kind = 'PERMISSION_MATRIX' AND active;
UPDATE policy_documents SET active = true WHERE kind = 'PERMISSION_MATRIX' AND version = 'reference-2026-12-09.2';
