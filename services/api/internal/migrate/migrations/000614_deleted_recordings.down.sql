-- Without the table nothing remembers which recordings were deleted.
SELECT skadia_rules.release('deleted_recordings');
DROP TABLE deleted_recordings;
DELETE FROM skadia_rules.tool_limit WHERE rel = 'deleted_recordings';
DELETE FROM skadia_rules.class WHERE rel = 'deleted_recordings';
