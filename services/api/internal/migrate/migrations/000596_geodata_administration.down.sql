DELETE FROM skadia_rules.purpose WHERE task='admin' AND starts_with(rel,'geo_');
SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c
WHERE rel IN ('geo_areas','geo_sources','geo_artifacts','geo_offline_state','geo_offline_cells','geo_area_requests');
