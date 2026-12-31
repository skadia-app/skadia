SELECT skadia_rules.release('agent_route_references');
DELETE FROM skadia_rules.purpose WHERE rel = 'agent_route_references';
DELETE FROM skadia_rules.tool_limit WHERE rel = 'agent_route_references';
DELETE FROM skadia_rules.class WHERE rel = 'agent_route_references';
DROP TABLE agent_route_references;
