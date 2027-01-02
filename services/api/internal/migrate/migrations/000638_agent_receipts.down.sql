-- Forgets which receipts external programs recorded. The documents, parts and
-- costs stay.
DELETE FROM agent_import_origins WHERE kind = 'receipt';
DELETE FROM agent_files WHERE format = 'pdf';
DROP INDEX agent_import_origins_receipt_file;
ALTER TABLE agent_import_origins DROP CONSTRAINT agent_import_origins_receipt,
    DROP COLUMN entries,
    DROP CONSTRAINT agent_import_origins_kind_check,
    ADD CONSTRAINT agent_import_origins_kind_check CHECK (kind IN ('recording', 'route'));
ALTER TABLE agent_files DROP CONSTRAINT agent_files_format_check,
    ADD CONSTRAINT agent_files_format_check CHECK (format IN ('fit', 'gpx', 'tcx'));
