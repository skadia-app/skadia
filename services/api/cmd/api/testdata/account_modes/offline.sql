-- The cells of the offline map failed. An archive that a new one replaces is
-- old enough to go at once; the server would wait ten minutes.
ALTER TABLE geo_offline_garbage ALTER superseded_at SET DEFAULT now() - interval '1 hour';
UPDATE geo_offline_cells SET fingerprint = NULL, error = '{"code":"synthetic"}';
SELECT 'cells', count(*) || ' cells' FROM geo_offline_cells;
