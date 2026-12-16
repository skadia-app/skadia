-- Manual CCR reclassification for e0e0e0e0-0003-4000-a000-000000000003.
-- This activity is a confirmed CCR dive (Garmin reports CCR, 62m depth, deco obligations)
-- but activity_dive_gases has no records for it, preventing automatic CCR detection.
UPDATE activities
SET sub_type = 'ccr_diving'
WHERE id = 'e0e0e0e0-0003-4000-a000-000000000003';
