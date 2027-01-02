-- Takes every write right of the external accesses away. They can still read.
DROP INDEX idx_notif_agent_waiting;
DROP TRIGGER agent_access_write_needs_read ON agent_accesses;
DROP FUNCTION public.agent_access_write_needs_read();
ALTER TABLE agent_accesses DROP COLUMN write_scopes;
DROP FUNCTION health_program_entry(jsonb, jsonb);
