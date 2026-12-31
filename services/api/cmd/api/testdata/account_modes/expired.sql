-- The account whose time to come back is over.
UPDATE users SET deleted_at = now() - interval '31 days' WHERE id = '$b$';
SELECT 'b', '$b$';
