DROP VIEW planning_members;
DELETE FROM families USING guest_plans WHERE families.id = guest_plans.family_id;
DROP TABLE guest_plans;
