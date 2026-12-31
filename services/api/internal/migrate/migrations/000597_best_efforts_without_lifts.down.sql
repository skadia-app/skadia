-- The queued rows only ask for a recalculation, which is valid with either
-- version.
DROP INDEX idx_best_efforts_ranking;
CREATE INDEX idx_best_efforts_ranking
    ON best_efforts (user_id, category, sport_group, elapsed_time_s ASC NULLS LAST);
DROP INDEX idx_best_efforts_power;
CREATE INDEX idx_best_efforts_power
    ON best_efforts (user_id, category, sport_group, value_numeric DESC NULLS LAST);
