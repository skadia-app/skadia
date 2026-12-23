DO $$
BEGIN
    IF EXISTS (SELECT FROM workshop_assignment_reviews) THEN
        RAISE EXCEPTION 'Resolve outstanding gear assignment reviews before downgrading';
    END IF;
END $$;
DROP TABLE workshop_assignment_reviews;
DROP FUNCTION workshop_invalidate_assignment_review();
