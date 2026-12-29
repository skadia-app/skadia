-- Lock the referenced tables in writer order. Allow automatic vacuum
-- time to yield on the larger tables before retrying the transaction.
SET LOCAL lock_timeout = '500ms';
LOCK TABLE public.segments IN ACCESS EXCLUSIVE MODE;
LOCK TABLE public.segment_versions IN ACCESS EXCLUSIVE MODE;
SET LOCAL lock_timeout = '3s';
LOCK TABLE public.target_course_eligibility_projection IN ACCESS EXCLUSIVE MODE;
LOCK TABLE public.activity_trait_projection IN ACCESS EXCLUSIVE MODE;

-- Release the dependent view. Startup installs the remaining rules once
-- roles exist, including on a fresh installation.
SELECT skadia_rules.release('target_course_eligibility_projection');
DROP TABLE public.target_course_eligibility_projection;
DROP TABLE public.activity_trait_projection;
DROP FUNCTION IF EXISTS skadia_rules.guard_target_course_eligibility_projection();

DELETE FROM skadia_rules.purpose WHERE rel IN ('activity_trait_projection', 'target_course_eligibility_projection');
DELETE FROM skadia_rules.class WHERE rel IN ('activity_trait_projection', 'target_course_eligibility_projection');
UPDATE skadia_rules.predicate_revision SET digest='9942aa019f51dd207d3222af26d2919f';
