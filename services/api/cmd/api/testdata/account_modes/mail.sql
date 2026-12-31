-- An administrator may send a test mail once a minute.
DELETE FROM email_rate_limits;
SELECT 'mailed', 'again';
