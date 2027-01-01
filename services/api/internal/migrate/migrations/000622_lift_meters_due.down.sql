SET LOCAL lock_timeout = '3s';
ALTER TABLE public.activity_lift_candidates DROP COLUMN meters_due_at;
