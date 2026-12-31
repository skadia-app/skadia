-- A short name for each route preview, which the user can tell apart in the
-- chat and in the confirmation. It gives no access to the preview.
ALTER TABLE agent_route_references ADD COLUMN label text CHECK (label IS NULL OR kind = 'preview' AND label ~ '^[A-Z][0-9]{2}$');
CREATE UNIQUE INDEX idx_agent_route_references_label ON agent_route_references (user_id, label) WHERE label IS NOT NULL;
