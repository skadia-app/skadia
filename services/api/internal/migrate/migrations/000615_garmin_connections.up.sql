-- The connection of an account to its Garmin account. It is not part of a data
-- export, and api_key_enc is encrypted and bound to the account.
CREATE TABLE garmin_connections (
    user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    -- Another one after disconnecting and connecting again.
    id uuid NOT NULL DEFAULT gen_random_uuid(),
    api_key_enc text NOT NULL CHECK (api_key_enc <> ''),
    key_expires_on date,
    garmin_owner_id bigint,
    -- The first local day of the activities to import. The year 1 means all.
    since date NOT NULL,
    -- An earlier day that applies once the selection for it is confirmed.
    earlier_since date CHECK (earlier_since < since),
    selection_confirmed boolean NOT NULL DEFAULT false,
    -- How often to look for new activities, 0 for never.
    interval_minutes integer NOT NULL DEFAULT 60 CHECK (interval_minutes IN (0, 15, 60, 360, 1440)),
    paused boolean NOT NULL DEFAULT false,
    -- Garmin asked for no further requests until then.
    throttled_until timestamptz,
    connected_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT garmin_connections_earlier_since CHECK (earlier_since IS NULL OR selection_confirmed)
);
ALTER TABLE garmin_connections ENABLE ROW LEVEL SECURITY;

-- What cannot be read from the activities about an entry of Garmin's list. It
-- outlives the connection. activity_id has no foreign key: deleting an activity
-- has to turn the entry into a remembered deletion, and a cascade would lock the
-- rows in another order than the imports do.
CREATE TABLE garmin_entries (
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    garmin_activity_id bigint NOT NULL,
    -- The activity of the same recording, which can have another ID or none.
    activity_id uuid,
    -- When the account chose to import it although it was deleted or left out
    -- before. Only a later deletion of the recording counts then.
    wanted_since timestamptz,
    PRIMARY KEY (user_id, garmin_activity_id),
    CONSTRAINT garmin_entries_not_empty CHECK (activity_id IS NOT NULL OR wanted_since IS NOT NULL)
);
CREATE INDEX garmin_entries_activity ON garmin_entries (user_id, activity_id) WHERE activity_id IS NOT NULL;
ALTER TABLE garmin_entries ENABLE ROW LEVEL SECURITY;

-- The roles of the tools reach neither table.
INSERT INTO skadia_rules.tool_limit(rel, deny_read) VALUES ('garmin_connections', true), ('garmin_entries', true);
INSERT INTO skadia_rules.purpose(task, rel, rights) VALUES
    ('rekey', 'garmin_connections', 'SELECT (user_id,api_key_enc), UPDATE (api_key_enc)');
