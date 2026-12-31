-- Administration of the map areas and of the requests of the users. It creates
-- whole areas; on existing areas it writes only the columns of a request or a
-- decision, not what a run records.
INSERT INTO skadia_rules.purpose(task,rel,rights) VALUES
    ('admin','geo_areas','SELECT, INSERT, UPDATE (label,features,categories,auto_update,desired_rev,refresh_requested_at,requested_ops,manual_requested_at,manual_ignore_disk,last_error,next_attempt_at,offline_max_zoom,offline_refresh_requested_at,updated_at)'),
    ('admin','geo_sources','SELECT, INSERT (id,pbf_url,state), UPDATE (size_bytes,size_checked_at,updated_at)'),
    ('admin','geo_artifacts','SELECT, UPDATE (cleanup_requested_at,updated_at)'),
    ('admin','geo_offline_state','SELECT, INSERT (move_requested_at,legacy_replace_confirmed_at), UPDATE (move_requested_at,legacy_replace_confirmed_at,updated_at)'),
    ('admin','geo_offline_cells','SELECT, UPDATE (error,next_attempt_at,updated_at)'),
    ('admin','geo_area_requests','SELECT, UPDATE (status,decided_by,decided_at,decision_note,area_id)');
