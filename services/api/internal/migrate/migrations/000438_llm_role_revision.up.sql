ALTER TABLE llm_system_config
  ADD COLUMN revision bigint NOT NULL DEFAULT 0,
  ADD COLUMN reasoning_effort text
    CHECK (reasoning_effort IN ('low', 'medium', 'high'));

CREATE FUNCTION bump_llm_role_revision() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  NEW.revision := OLD.revision + 1;
  RETURN NEW;
END;
$$;

CREATE TRIGGER llm_role_revision
  BEFORE UPDATE ON llm_system_config
  FOR EACH ROW EXECUTE FUNCTION bump_llm_role_revision();
