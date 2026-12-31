-- An account from the time when its address was not confirmed.
UPDATE users SET email_verified = false WHERE id = '$a$';
SELECT 'a', '$a$';
