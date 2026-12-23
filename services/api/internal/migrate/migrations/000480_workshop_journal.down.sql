DO $$
BEGIN
    IF EXISTS (SELECT FROM workshop_requests) THEN
        RAISE EXCEPTION 'workshop journal in use, restore the pre-upgrade backup';
    END IF;
END $$;
DROP TABLE workshop_operations;
DROP TABLE workshop_requests;
