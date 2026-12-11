-- Area requests: a user asks the admins for a catalogue region or a
-- rectangle with the features they need. An admin approves a request by
-- creating (or linking) an area, or declines it with a note.
--
-- The rectangle and the note are visible to admins and to the requester
-- only. Withdrawn requests stay for 24 hours so that the per-user creation
-- limit (10 per 24 h) also counts them; decided requests stay for 180 days
-- after the decision. The API removes older ones.

CREATE TABLE geo_area_requests (
    id                    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id               uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind                  text NOT NULL CHECK (kind IN ('catalog', 'bbox')),
    -- Catalogue region of a 'catalog' request.
    region_id             text CHECK (region_id IS NULL OR region_id ~ '^[a-z0-9-]+$'),
    -- Rectangle of a 'bbox' request.
    min_lon               double precision,
    min_lat               double precision,
    max_lon               double precision,
    max_lat               double precision,
    features              text[] NOT NULL CHECK (cardinality(features) > 0),
    note                  text NOT NULL DEFAULT '' CHECK (char_length(note) <= 1000),
    status                text NOT NULL DEFAULT 'pending'
                          CHECK (status IN ('pending', 'approved', 'declined', 'withdrawn')),
    -- The admin who decided; no foreign key, the decision outlives the
    -- admin's account.
    decided_by            uuid,
    decided_at            timestamptz,
    decision_note         text CHECK (decision_note IS NULL OR char_length(decision_note) <= 1000),
    -- The area the approval created or linked.
    area_id               text REFERENCES geo_areas(id) ON DELETE SET NULL,
    -- Set once the requester was told that the linked area finished its
    -- first run; makes that notification one-shot.
    first_run_notified_at timestamptz,
    created_at            timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT geo_area_requests_shape CHECK (
        (kind = 'catalog' AND region_id IS NOT NULL
            AND min_lon IS NULL AND min_lat IS NULL AND max_lon IS NULL AND max_lat IS NULL)
        OR (kind = 'bbox' AND region_id IS NULL
            AND min_lon IS NOT NULL AND min_lat IS NOT NULL AND max_lon IS NOT NULL AND max_lat IS NOT NULL
            AND min_lon >= -180 AND max_lon <= 180 AND min_lon < max_lon
            AND min_lat >= -85 AND max_lat <= 85 AND min_lat < max_lat)),
    CONSTRAINT geo_area_requests_decision CHECK (
        (status IN ('approved', 'declined')) = (decided_at IS NOT NULL)
        AND (status IN ('approved', 'declined') OR (decided_by IS NULL AND decision_note IS NULL))),
    CONSTRAINT geo_area_requests_approved_only CHECK (
        status = 'approved' OR (area_id IS NULL AND first_run_notified_at IS NULL))
);

COMMENT ON TABLE geo_area_requests IS
    'requests of users for a geodata area; rectangle and note are visible to admins and the requester only';

-- Own requests and the per-user limits.
CREATE INDEX geo_area_requests_user_created ON geo_area_requests (user_id, created_at);
-- The admin list shows pending requests first.
CREATE INDEX geo_area_requests_pending ON geo_area_requests (created_at) WHERE status = 'pending';
-- Approved requests whose first-run notification is still due.
CREATE INDEX geo_area_requests_first_run_due ON geo_area_requests (area_id)
    WHERE status = 'approved' AND first_run_notified_at IS NULL AND area_id IS NOT NULL;

-- The API pool connects as the table owner; no other role reads the table.
ALTER TABLE geo_area_requests ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON geo_area_requests FROM PUBLIC;

DO $readonly_revoke$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_readonly') THEN
        REVOKE ALL ON geo_area_requests FROM skadia_readonly;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_sql_agent') THEN
        REVOKE ALL ON geo_area_requests FROM skadia_sql_agent;
    END IF;
END;
$readonly_revoke$;
