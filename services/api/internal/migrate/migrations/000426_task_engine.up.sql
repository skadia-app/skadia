-- Central task engine: workers, schedules, run columns on background_jobs,
-- worker stamping of running job rows, and the built-in OSM update schedule.

-- ---------------------------------------------------------------------------
-- 1. Last global cleanup of rows left 'running' by earlier processes.
--
-- From this migration on, running rows carry the worker that owns them and
-- are only ever reaped when that worker is dead. Rows written before carry no
-- owner, so they are ended once here. photo_clip_embed rows belong to the ML
-- service, which runs its own startup cleanup. Lease jobs (run_params set)
-- survive restarts by design: any process claims them once their lease is
-- absent or expired, so they keep running.
-- ---------------------------------------------------------------------------
UPDATE background_jobs
   SET status = 'failed',
       finished_at = now(),
       error = 'interrupted'
 WHERE status = 'running'
   AND job_type <> 'photo_clip_embed'
   AND run_params IS NULL;

UPDATE garmin_import_jobs
   SET status = 'failed',
       completed_at = now(),
       errors = jsonb_build_array('Import durch Server-Neustart unterbrochen. Bitte erneut starten.')
 WHERE status = 'running';

UPDATE strava_import_jobs
   SET status = 'failed',
       completed_at = now(),
       errors = jsonb_build_array('Import durch Server-Neustart unterbrochen. Bitte erneut starten.')
 WHERE status = 'running';

-- ---------------------------------------------------------------------------
-- 2. Tables.
-- ---------------------------------------------------------------------------
CREATE TABLE task_workers (
    worker_id    text PRIMARY KEY,
    hostname     text NOT NULL,
    started_at   timestamptz NOT NULL DEFAULT now(),
    heartbeat_at timestamptz NOT NULL DEFAULT now(),
    runs_tasks   boolean NOT NULL,
    volumes      text[] NOT NULL DEFAULT '{}'
);

CREATE TABLE task_schedules (
    id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    task_key             text NOT NULL,
    scope                text NOT NULL CHECK (scope IN ('system', 'user')),
    user_id              uuid REFERENCES users(id) ON DELETE CASCADE,
    builtin_key          text UNIQUE,
    -- Tombstone: a retired built-in schedule is never seeded again and never claimed.
    retired              boolean NOT NULL DEFAULT false,
    label                text,
    params               jsonb NOT NULL DEFAULT '{}',
    kind                 text NOT NULL CHECK (kind IN ('interval', 'calendar', 'once', 'event')),
    interval_seconds     integer CHECK (interval_seconds >= 60),
    cal_frequency        text CHECK (cal_frequency IN ('daily', 'weekly', 'monthly')),
    -- Every N days, weeks or months.
    cal_every            smallint NOT NULL DEFAULT 1 CHECK (cal_every BETWEEN 1 AND 99),
    -- First day of the rhythm; required when cal_every > 1.
    cal_anchor           date,
    -- ISO weekday, 1 = Monday.
    cal_weekday          smallint CHECK (cal_weekday BETWEEN 1 AND 7),
    cal_day              smallint CHECK (cal_day BETWEEN 1 AND 31),
    cal_time             time,
    timezone             text,
    run_at               timestamptz,
    event_key            text,
    pending_event        jsonb,
    enabled              boolean NOT NULL DEFAULT true,
    next_run_at          timestamptz,
    rerun_requested      boolean NOT NULL DEFAULT false,
    ignore_window_once   boolean NOT NULL DEFAULT false,
    -- Who set the pending next_run_at; NULL = the schedule's own timing.
    next_trigger         text CHECK (next_trigger IN ('manual', 'retry', 'event', 'start', 'task')),
    -- No foreign key: transient marker for the notification target.
    requested_by         uuid,
    retry_attempt        smallint NOT NULL DEFAULT 0,
    last_run_at          timestamptz,
    last_status          text,
    last_error           text,
    last_job_id          uuid,
    consecutive_failures integer NOT NULL DEFAULT 0,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    CHECK ((scope = 'user') = (user_id IS NOT NULL)),
    CHECK (kind <> 'interval' OR interval_seconds IS NOT NULL),
    CHECK (kind <> 'calendar' OR (cal_frequency IS NOT NULL AND cal_time IS NOT NULL AND timezone IS NOT NULL)),
    CHECK (cal_frequency IS DISTINCT FROM 'weekly' OR cal_weekday IS NOT NULL),
    CHECK (cal_frequency IS DISTINCT FROM 'monthly' OR cal_day IS NOT NULL),
    CHECK (cal_every = 1 OR cal_anchor IS NOT NULL),
    CHECK (kind <> 'once' OR run_at IS NOT NULL),
    CHECK (kind <> 'event' OR event_key IS NOT NULL)
);

CREATE INDEX task_schedules_due ON task_schedules (next_run_at)
    WHERE enabled AND NOT retired AND next_run_at IS NOT NULL;
CREATE INDEX task_schedules_user ON task_schedules (user_id) WHERE user_id IS NOT NULL;

-- Neither table is readable by skadia_readonly in this stage.
DO $readonly_revoke$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_readonly') THEN
        REVOKE ALL ON task_workers FROM skadia_readonly;
        REVOKE ALL ON task_schedules FROM skadia_readonly;
    END IF;
END;
$readonly_revoke$;

-- ---------------------------------------------------------------------------
-- 3. Run columns on the job tables.
-- ---------------------------------------------------------------------------
ALTER TABLE background_jobs
    ADD COLUMN task_key            text,
    ADD COLUMN schedule_id         uuid REFERENCES task_schedules(id) ON DELETE SET NULL,
    ADD COLUMN triggered_by        text,
    ADD COLUMN attempt             smallint NOT NULL DEFAULT 1,
    ADD COLUMN resource_class      text,
    ADD COLUMN worker_id           text,
    ADD COLUMN cancellable         boolean NOT NULL DEFAULT false,
    ADD COLUMN cancel_requested_at timestamptz;

CREATE INDEX background_jobs_task ON background_jobs (task_key, started_at DESC)
    WHERE task_key IS NOT NULL;
CREATE INDEX background_jobs_runs_started ON background_jobs (started_at DESC, id DESC)
    WHERE task_key IS NOT NULL;
CREATE INDEX background_jobs_worker ON background_jobs (worker_id) WHERE status = 'running';

ALTER TABLE garmin_import_jobs ADD COLUMN worker_id text;
ALTER TABLE strava_import_jobs ADD COLUMN worker_id text;

-- The session that set an unstamped row running: its login role and client
-- address (NULL address = Unix socket). Set only when worker_id stays NULL
-- and the row is not a lease job; see section 4.
ALTER TABLE background_jobs
    ADD COLUMN writer_role text,
    ADD COLUMN writer_addr inet;
ALTER TABLE garmin_import_jobs
    ADD COLUMN writer_role text,
    ADD COLUMN writer_addr inet;
ALTER TABLE strava_import_jobs
    ADD COLUMN writer_role text,
    ADD COLUMN writer_addr inet;

-- Seconds the last successful update of a region took (patch, import, enrichment).
ALTER TABLE osm_import_regions ADD COLUMN update_duration_s integer;

-- ---------------------------------------------------------------------------
-- 4. Worker stamping. A row becomes 'running' at many call sites, so the
-- owner is set by the database from the session variable skadia.worker_id,
-- which only the server's worker pool sets. Unstamped sessions (other
-- services, command-line subcommands, tests, a server of an earlier version)
-- leave worker_id NULL. For such a row the trigger records the writing
-- session's login role and client address instead (writer_role,
-- writer_addr): the engine ends it as interrupted only once no unstamped
-- session of that role from that address is connected to the database any
-- more, so a process that may still run the job keeps it.
--
-- Lease jobs (background_jobs rows with run_params) stay unstamped as well:
-- the process that inserts one is not the one that runs it. Their owner is
-- the lease (locked_by, lease_until); a lease that is absent or expired is
-- claimed by any process, so the engine never reaps, takes over or ends them.
-- The nested IF keeps the run_params reference away from the import tables,
-- which have no such column.
-- ---------------------------------------------------------------------------
CREATE FUNCTION stamp_job_worker() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status = 'running'
       AND (TG_OP = 'INSERT' OR OLD.status IS DISTINCT FROM 'running') THEN
        NEW.worker_id := NULLIF(current_setting('skadia.worker_id', true), '');
        NEW.writer_role := NULL;
        NEW.writer_addr := NULL;
        IF TG_TABLE_NAME = 'background_jobs' THEN
            IF NEW.run_params IS NOT NULL THEN
                NEW.worker_id := NULL;
                RETURN NEW;
            END IF;
        END IF;
        IF NEW.worker_id IS NULL THEN
            NEW.writer_role := session_user;
            NEW.writer_addr := inet_client_addr();
        END IF;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER background_jobs_stamp_worker
    BEFORE INSERT OR UPDATE OF status ON background_jobs
    FOR EACH ROW EXECUTE FUNCTION stamp_job_worker();
CREATE TRIGGER garmin_import_jobs_stamp_worker
    BEFORE INSERT OR UPDATE OF status ON garmin_import_jobs
    FOR EACH ROW EXECUTE FUNCTION stamp_job_worker();
CREATE TRIGGER strava_import_jobs_stamp_worker
    BEFORE INSERT OR UPDATE OF status ON strava_import_jobs
    FOR EACH ROW EXECUTE FUNCTION stamp_job_worker();

-- ---------------------------------------------------------------------------
-- 5. Built-in OSM update schedule from the shared setting stored on every
-- osm_import_regions row. The stored hour is interpreted as UTC (the
-- containers' zone so far). Rows of imported regions carry the setting the
-- admin saved last (the save writes only those), so they are preferred.
-- The API did not validate the values; out-of-range values fall back to the
-- defaults instead of failing the migration. Every interval other than
-- 'manual' enables the schedule; values other than 'monthly' become weekly.
-- ---------------------------------------------------------------------------
INSERT INTO task_schedules (task_key, scope, builtin_key, kind, cal_frequency,
                            cal_weekday, cal_day, cal_time, timezone, enabled)
SELECT 'geodata.osm_update', 'system', 'geodata.osm_update', 'calendar',
       CASE WHEN s.update_interval = 'monthly' THEN 'monthly' ELSE 'weekly' END,
       CASE WHEN s.update_weekday BETWEEN 1 AND 7 THEN s.update_weekday ELSE 1 END,
       CASE WHEN s.update_day BETWEEN 1 AND 31 THEN s.update_day ELSE 1 END,
       make_time(CASE WHEN s.update_hour BETWEEN 0 AND 23 THEN s.update_hour ELSE 3 END, 0, 0),
       'UTC',
       COALESCE(s.update_interval, 'manual') <> 'manual'
  FROM (SELECT update_interval, update_weekday, update_day, update_hour
          FROM osm_import_regions
         ORDER BY (status IN ('imported', 'needs_redownload')) DESC, imported_at, region_id
         LIMIT 1) s
UNION ALL
SELECT 'geodata.osm_update', 'system', 'geodata.osm_update', 'calendar',
       'weekly', 1, 1, '03:00', 'UTC', false
 WHERE NOT EXISTS (SELECT 1 FROM osm_import_regions)
ON CONFLICT (builtin_key) DO NOTHING;
