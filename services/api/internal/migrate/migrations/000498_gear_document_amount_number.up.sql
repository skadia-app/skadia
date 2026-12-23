-- Uploads once accepted the text "NaN" as an amount. JSON has no such number
-- and it does not convert to cents, so one row made the documents of its
-- equipment unreadable and kept the account from being converted. The amount
-- becomes unknown; the document stays.
UPDATE gear_documents SET document_amount = NULL WHERE document_amount = 'NaN';

ALTER TABLE gear_documents
    DROP CONSTRAINT IF EXISTS gear_documents_amount_number,
    ADD CONSTRAINT gear_documents_amount_number CHECK (document_amount <> 'NaN');
