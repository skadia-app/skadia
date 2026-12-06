-- Restore the pre-migration canonical trigger function without fusion_invalidated_at.
CREATE OR REPLACE FUNCTION invalidate_fusion_cache() RETURNS trigger AS $$
DECLARE
    affected_user UUID;
BEGIN
    IF TG_OP = 'DELETE' THEN
        affected_user := OLD.user_id;
    ELSE
        affected_user := NEW.user_id;
    END IF;
    UPDATE users
    SET fusion_invalidation_seq = fusion_invalidation_seq + 1
    WHERE id = affected_user;
    IF TG_OP = 'DELETE' THEN RETURN OLD; ELSE RETURN NEW; END IF;
END;
$$ LANGUAGE plpgsql;

ALTER TABLE users DROP COLUMN IF EXISTS fusion_invalidated_at;
ALTER TABLE users ALTER COLUMN fusion_invalidation_seq SET DEFAULT 1;
