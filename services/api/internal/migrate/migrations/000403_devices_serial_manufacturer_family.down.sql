-- Restores the serial index without manufacturer family. Devices that only
-- the family-scoped index allows (same user, type and serial number in two
-- manufacturer families) cannot be represented under the old key; merge or
-- delete them before rolling back.
DO $$
DECLARE
    conflict_groups bigint;
    example_ids text;
BEGIN
    WITH conflicts AS (
        SELECT array_agg(id ORDER BY id) AS ids
        FROM devices
        WHERE serial_number IS NOT NULL
        GROUP BY user_id, type, serial_number
        HAVING count(*) > 1
    )
    SELECT count(*),
           (SELECT string_agg(e::text, ', ')
              FROM (SELECT unnest(ids) AS e FROM conflicts LIMIT 5) ex)
      INTO conflict_groups, example_ids
      FROM conflicts;

    IF conflict_groups > 0 THEN
        RAISE EXCEPTION 'cannot restore idx_devices_serial on (user_id, type, serial_number): % serial number group(s) share devices across manufacturer families (example device ids: %)',
            conflict_groups, example_ids;
    END IF;
END $$;

DROP INDEX IF EXISTS idx_devices_serial;
CREATE UNIQUE INDEX idx_devices_serial
    ON devices (user_id, type, serial_number)
    WHERE serial_number IS NOT NULL;

DROP FUNCTION IF EXISTS skadia_device_manufacturer_family(integer);
