-- Loses data: ends every external access together with its keys. The program
-- before knows neither.

-- The generated rules use the columns that go. The next start builds them anew.
SELECT skadia_rules.release('user_api_keys', 'agent_accesses');

-- A forced policy hides all rows from an owner without superuser rights. The
-- external accesses would stay and the older rule for the kind would fail.
ALTER TABLE agent_accesses NO FORCE ROW LEVEL SECURITY;
DELETE FROM agent_accesses WHERE kind = 'external';
ALTER TABLE agent_accesses FORCE ROW LEVEL SECURITY;

DELETE FROM skadia_rules.composite_link WHERE child = 'user_api_keys' AND columns = '{user_id,access_id}';

ALTER TABLE user_api_keys DROP COLUMN access_id;

ALTER TABLE agent_accesses
    DROP CONSTRAINT agent_accesses_account_id_key,
    DROP CONSTRAINT agent_accesses_name_by_kind,
    DROP CONSTRAINT agent_accesses_kind_known,
    DROP COLUMN name,
    ADD CONSTRAINT agent_accesses_kind_known CHECK (kind IN ('assistant'));
