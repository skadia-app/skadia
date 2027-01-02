-- Discards operation history and pending requests. Audit entries remain.
SELECT skadia_rules.release('agent_operations');
DELETE FROM skadia_rules.composite_link WHERE child = 'agent_operations';
DELETE FROM skadia_rules.purpose WHERE rel = 'agent_operations';
DELETE FROM skadia_rules.tool_limit WHERE rel = 'agent_operations';
DELETE FROM skadia_rules.class WHERE rel = 'agent_operations';
DROP TABLE agent_operations;
DROP FUNCTION public.clear_operation_request();
