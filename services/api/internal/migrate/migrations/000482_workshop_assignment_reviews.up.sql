-- An automatic match with no evidence of active status is a proposal.
-- Keep it out of usage totals and retain the original time for review.
CREATE TABLE workshop_assignment_reviews (
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    activity_id uuid NOT NULL REFERENCES activities(id) ON DELETE CASCADE,
    gear_id uuid NOT NULL,
    started_at timestamptz NOT NULL,
    source text NOT NULL CHECK (source IN ('rule','import','default','fusion','split')),
    role_key text NOT NULL DEFAULT 'primary',
    PRIMARY KEY (user_id, activity_id, gear_id),
    CONSTRAINT workshop_assignment_reviews_gear_owner
        FOREIGN KEY (user_id, gear_id) REFERENCES gear(user_id, id) ON DELETE CASCADE
);
CREATE INDEX workshop_assignment_reviews_activity ON workshop_assignment_reviews (activity_id);
CREATE INDEX workshop_assignment_reviews_gear ON workshop_assignment_reviews (gear_id);
ALTER TABLE workshop_assignment_reviews ENABLE ROW LEVEL SECURITY;
CREATE POLICY workshop_owner ON workshop_assignment_reviews
    USING (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid)
    WITH CHECK (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid);

CREATE TRIGGER workshop_assignment_review_owner
    BEFORE INSERT OR UPDATE OF user_id, activity_id, gear_id ON workshop_assignment_reviews
    FOR EACH ROW EXECUTE FUNCTION activity_gear_assignments_user_match();

CREATE FUNCTION workshop_invalidate_assignment_review() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    PERFORM workshop_invalidate(ARRAY[OLD.user_id, NEW.user_id]);
    RETURN NULL;
END $$;
CREATE TRIGGER workshop_source AFTER INSERT OR UPDATE OR DELETE ON workshop_assignment_reviews
    FOR EACH ROW EXECUTE FUNCTION workshop_invalidate_assignment_review();
