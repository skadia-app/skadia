-- Device identity by serial number is scoped by manufacturer family.
--
-- One family groups the manufacturer IDs that the same physical device can
-- report across files: garmin (1), dynastream_oem (13), dynastream (14),
-- tacx (89), plus "unknown" (NULL, 0) and "invalid" (65535 as uint16,
-- -1 when stored through a signed 16-bit sensor field). Every other
-- manufacturer forms its own family.
--
-- Why unknown/invalid IDs belong to the garmin family: migration 000187
-- dropped manufacturer_id from the serial index because the same physical
-- sensor is recorded as garmin (1) in some files and as invalid (-1) in
-- others, and the previous lookup already treated 0/NULL/65535 as garmin.
-- In existing data, unknown/invalid IDs with a serial number almost only
-- occur on sensors of that family. Trade-off: a device of another
-- manufacturer whose file omits the manufacturer is grouped with the garmin
-- family instead of with its own manufacturer's row.
--
-- This function is the single source of truth for that grouping: the unique
-- index below and the device lookup/upsert in the API both call it, so the
-- lookup rule and the uniqueness rule cannot drift apart. The Go mirror used
-- before any database access is model.DeviceManufacturerFamily; keep both
-- identical.
CREATE FUNCTION skadia_device_manufacturer_family(manufacturer_id integer)
RETURNS integer
LANGUAGE sql
IMMUTABLE
PARALLEL SAFE
AS $$
    SELECT CASE
        WHEN manufacturer_id IS NULL
          OR manufacturer_id IN (-1, 0, 1, 13, 14, 89, 65535) THEN 1
        ELSE manufacturer_id
    END
$$;

-- The previous index keyed on (user_id, type, serial_number) only, so an
-- insert for a second manufacturer with the same serial collided with the
-- first manufacturer's row. The new key is strictly finer, so every existing
-- row already satisfies it.
DROP INDEX IF EXISTS idx_devices_serial;
CREATE UNIQUE INDEX idx_devices_serial
    ON devices (user_id, type, skadia_device_manufacturer_family(manufacturer_id), serial_number)
    WHERE serial_number IS NOT NULL;
