-- The account of the other service, whose code waits for a slow test, and
-- the code of an app with the proof that belongs to it.
UPDATE auth_codes SET expires_at = '2100-01-01';
INSERT INTO auth_codes (user_id, code_hash, code_challenge, redirect_uri, expires_at)
SELECT id, encode(sha256('synthetic-code'), 'hex'), rtrim(translate(encode(sha256('synthetic-verifier'), 'base64'), '+/', '-_'), '='), '', '2100-01-01'
FROM users WHERE email = 'social@example.invalid';
SELECT 'd', id FROM users WHERE email = 'social@example.invalid';
