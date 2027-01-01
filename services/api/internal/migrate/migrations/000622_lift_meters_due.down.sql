SET LOCAL lock_timeout = '3s';
DELETE FROM skadia_rules.purpose WHERE task='upkeep' AND rel='activity_lift_candidates';
SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE rel='activity_lift_candidates';
ALTER TABLE public.activity_lift_candidates DROP COLUMN meters_due_at;
