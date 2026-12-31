-- Suspicious efforts rank behind all others, so the rankings read both kinds
-- separately.
DROP INDEX idx_best_efforts_ranking;
CREATE INDEX idx_best_efforts_ranking
    ON best_efforts (user_id, category, sport_group, suspicious, elapsed_time_s ASC NULLS LAST);
DROP INDEX idx_best_efforts_power;
CREATE INDEX idx_best_efforts_power
    ON best_efforts (user_id, category, sport_group, suspicious, value_numeric DESC NULLS LAST);

-- Best efforts now leave out lifts and mark results nobody can reach. Stored
-- efforts in categories of distance and ascent are computed again.
INSERT INTO activity_derived_recompute_queue AS q (activity_id, user_id, bulk, requested_at)
SELECT a.id, a.user_id, true, clock_timestamp()
  FROM activities a
 WHERE EXISTS (
       SELECT 1 FROM best_efforts be
        WHERE be.activity_id = a.id
          AND (be.category LIKE 'dist\_%' OR be.category LIKE 'elev\_%'
               OR be.category IN ('sup_longest_distance', 'sup_most_elevation', 'sup_biggest_climb')))
 ORDER BY a.user_id, a.started_at DESC, a.id
ON CONFLICT (activity_id) DO UPDATE
   SET requested_at = clock_timestamp(),
       attempts = 0,
       last_error = NULL,
       recompute_derived = true;
