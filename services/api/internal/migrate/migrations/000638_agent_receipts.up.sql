-- External programs hand over receipts as PDF files.
ALTER TABLE agent_files DROP CONSTRAINT agent_files_format_check,
    ADD CONSTRAINT agent_files_format_check CHECK (format IN ('fit', 'gpx', 'tcx', 'pdf'));

-- A receipt that was recorded: source is the seller, external_id the number on it,
-- and the target its document. entries lists, for each position and piece, what
-- was created, as [[{"kind": ..., "id": ...}]].
ALTER TABLE agent_import_origins DROP CONSTRAINT agent_import_origins_kind_check,
    ADD CONSTRAINT agent_import_origins_kind_check CHECK (kind IN ('recording', 'route', 'receipt')),
    ADD COLUMN entries jsonb,
    ADD CONSTRAINT agent_import_origins_receipt CHECK (
        CASE WHEN kind = 'receipt' THEN target_own IS TRUE AND (end_reason = 'done') IS TRUE AND (jsonb_typeof(entries) = 'array') IS TRUE ELSE entries IS NULL END);
-- The same file is recorded once, whatever seller and number come with it.
CREATE UNIQUE INDEX agent_import_origins_receipt_file ON agent_import_origins (user_id, file_hash) WHERE kind = 'receipt';
