-- Shared only across requests to the same backend. No prompts, keys, URLs,
-- user data or model responses are persisted here.
CREATE TABLE llm_parameter_rules (
    scope bytea NOT NULL CHECK (octet_length(scope) = 32),
    rule text NOT NULL CHECK (rule IN ('presence_penalty','temperature','top_p',
        'parallel_tool_calls','stream_options','reasoning_effort','max_tokens')),
    value_key text NOT NULL CHECK (length(value_key) <= 32 AND (
        value_key = '' OR
        (rule = 'reasoning_effort' AND value_key IN ('low','medium','high')) OR
        (rule IN ('presence_penalty','temperature','top_p') AND
            value_key ~ '^-?(0|[1-9][0-9]*)([.][0-9]+)?(e[+-]?[0-9]+)?$'))),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (scope, rule, value_key)
);
CREATE INDEX llm_parameter_rules_expiry ON llm_parameter_rules (expires_at);

CREATE TABLE llm_backend_state (
    scope bytea PRIMARY KEY CHECK (octet_length(scope) = 32),
    owner uuid,
    lease_until timestamptz,
    next_eval_at timestamptz NOT NULL DEFAULT '-infinity',
    blocked_until timestamptz NOT NULL DEFAULT '-infinity',
    blocked_code text CHECK (blocked_code IN ('rate_limited','quota_exhausted')),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((owner IS NULL) = (lease_until IS NULL)),
    CHECK ((blocked_code IS NULL) = (blocked_until = '-infinity'))
);
CREATE INDEX llm_backend_state_updated ON llm_backend_state (updated_at);
REVOKE ALL ON llm_parameter_rules, llm_backend_state FROM PUBLIC;
