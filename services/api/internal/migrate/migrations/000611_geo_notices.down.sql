SELECT skadia_rules.release('geo_notice_ways', 'geo_notice_areas', 'geo_notices', 'geo_notice_sources');
DELETE FROM skadia_rules.purpose WHERE rel IN ('geo_notice_ways', 'geo_notice_areas', 'geo_notices', 'geo_notice_sources');
DELETE FROM skadia_rules.tool_limit WHERE rel IN ('geo_notice_ways', 'geo_notice_areas', 'geo_notices', 'geo_notice_sources');
DELETE FROM skadia_rules.class WHERE rel IN ('geo_notice_ways', 'geo_notice_areas', 'geo_notices', 'geo_notice_sources');
DROP TABLE geo_notice_ways, geo_notice_areas, geo_notices, geo_notice_sources;
