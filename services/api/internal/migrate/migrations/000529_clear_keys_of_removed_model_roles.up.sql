-- Model roles that no longer exist are not shown anywhere, but could keep an
-- API key that nobody can see or change.
UPDATE llm_system_config
SET api_key_enc = NULL
WHERE role NOT IN ('tool_agent', 'document_extract', 'markdown_extract', 'vision')
  AND api_key_enc IS NOT NULL;
