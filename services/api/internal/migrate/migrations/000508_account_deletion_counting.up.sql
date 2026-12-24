-- The ranks, records and counts of segments are to leave out accounts that are
-- marked as deleted. Marking an account and restoring it therefore make every
-- segment it rode due for a refresh, also those nobody else rode.

-- A change of an account has no activity.
ALTER TABLE counting_changes ALTER COLUMN activity_id DROP NOT NULL;
COMMENT ON COLUMN counting_changes.activity_id IS
    'the changed activity; NULL if an account was deleted, restored or removed: then the segments of segment_ids are due, or without any every segment the account rode';

-- Records only that the account changed. The background job looks up the
-- segments after the commit: an effort that is stored while the account is
-- being marked would be missing here.
CREATE FUNCTION counting_changes_from_account() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    INSERT INTO counting_changes (user_id) VALUES (NEW.id);
    RETURN NULL;
END $$;

REVOKE ALL ON FUNCTION counting_changes_from_account() FROM PUBLIC;

CREATE TRIGGER counting_changes_account AFTER UPDATE ON users FOR EACH ROW
    WHEN ((OLD.deleted_at IS NULL) <> (NEW.deleted_at IS NULL))
    EXECUTE FUNCTION counting_changes_from_account();

-- Accounts that are marked as deleted already.
INSERT INTO counting_changes (user_id) SELECT id FROM users WHERE deleted_at IS NOT NULL;
