DROP TABLE workshop_restore_notices;
DROP TRIGGER workshop_takeover_settled ON workshop_accounts;
DROP FUNCTION workshop_takeover_settled();
DROP TRIGGER workshop_takeover_pending ON users;
DROP FUNCTION workshop_takeover_pending();
DROP TABLE workshop_takeover_checks;
