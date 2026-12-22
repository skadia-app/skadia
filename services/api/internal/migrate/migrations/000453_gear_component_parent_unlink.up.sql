-- Deleting a component, or the gear it sits on, clears the link of components
-- that named it as their parent instead of failing.
ALTER TABLE gear_components DROP CONSTRAINT gear_components_parent_component_id_fkey;

-- Clear links that do not satisfy the rule for parents: another component of
-- the same account.
UPDATE gear_components AS c
   SET parent_component_id = NULL
  FROM gear AS g, gear_components AS p, gear AS pg
 WHERE g.id = c.gear_id
   AND p.id = c.parent_component_id
   AND pg.id = p.gear_id
   AND (pg.user_id <> g.user_id OR p.id = c.id);

ALTER TABLE gear_components
    ADD CONSTRAINT gear_components_parent_component_id_fkey
    FOREIGN KEY (parent_component_id) REFERENCES gear_components (id) ON DELETE SET NULL;
