import type { ActiveJob } from '@/api/jobs'
import { fmtNumber } from '@/lib/format'
import { getJobMessageLabel, getJobPhaseLabel, getJobRowPhaseLabel, getJobStatusLabel } from '@/lib/jobLabels'

interface JobTranslator {
  (key: string): string
  (key: string, options: Record<string, unknown>): string
}

interface JobProgressProps {
  job: ActiveJob
  percent: number | null
  t: JobTranslator
}

const COUNT_LABELS = new Map([
  ['segment_recompute', 'jobs.progress.activitiesRecompute'],
  ['segment_recalculation', 'jobs.progress.activitiesRecompute'],
  ['photo_preview_recompute', 'jobs.progress.photosProcessed'],
  ['photo_thumb_recompute', 'jobs.progress.photosProcessed'],
  ['photo_clip_embed', 'jobs.progress.photosIndexed'],
  ['photo_embed_backfill', 'jobs.progress.photosIndexed'],
  ['phash_backfill', 'jobs.progress.photosAnalyzed'],
  ['tile_build', 'jobs.progress.tiles'],
  ['activity_recompute_all', 'jobs.progress.activities'],
  ['activity_recompute', 'jobs.progress.activities'],
  ['fusion_queue_compute', 'jobs.progress.recordingPairs'],
  ['garmin_import', 'jobs.progress.categories'],
  ['agent.import', 'jobs.progress.activities'],
  ['garmin.fetch', 'jobs.progress.activities'],
  ['strava_import', 'jobs.progress.categories'],
  ['komoot_import', 'jobs.progress.tours'],
])

function formatCount(n: number): string {
  if (n >= 1_000_000) return `${fmtNumber(n / 1_000_000, 1)}M`
  if (n >= 1_000) return `${fmtNumber(n / 1_000, 1)}k`
  return String(n)
}

function formatElapsed(startedAt: string, t: JobTranslator): string {
  const mins = Math.floor((Date.now() - new Date(startedAt).getTime()) / 60000)
  if (mins < 1) return t('jobs.elapsed.justStarted')
  const hours = Math.floor(mins / 60)
  if (hours === 0) return t('jobs.elapsed.minutes', { count: mins })
  return t('jobs.elapsed.hoursMinutes', { hours, minutes: (mins % 60).toString().padStart(2, '0') })
}

export function JobProgressBar({ percent }: { percent: number | null }) {
  return (
    <div className="mt-1 h-1 bg-neutral-100 dark:bg-neutral-700 rounded-full overflow-hidden relative">
      {percent !== null ? (
        <div
          className="h-full bg-accent-DEFAULT rounded-full transition-all duration-500"
          style={{ width: `${percent}%` }}
        />
      ) : (
        <div
          className="h-full w-full rounded-full bg-accent-DEFAULT/40 animate-[shimmer_1.5s_ease-in-out_infinite]"
          style={{
            backgroundImage:
              'linear-gradient(90deg, transparent 0%, var(--color-accent-DEFAULT) 50%, transparent 100%)',
            backgroundSize: '200% 100%',
          }}
        />
      )}
    </div>
  )
}

function OSMJobProgress({ job, percent, t }: JobProgressProps) {
  const message = getJobMessageLabel(job)
  if (job.status !== 'running') {
    return (
      <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-0.5">
        {message ?? getJobStatusLabel(job.status)}
      </p>
    )
  }

  const phaseLabel = message ?? (job.phase ? getJobPhaseLabel(job.phase) : null)
  const countsWays = job.job_type === 'osm_enrichment' && job.progress_total > 100
  return (
    <>
      {phaseLabel && <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">{phaseLabel}</p>}
      {countsWays && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
          {t('jobs.progress.ways', {
            current: formatCount(job.progress_current),
            total: formatCount(job.progress_total),
          })}
        </p>
      )}
      <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-0.5">{formatElapsed(job.started_at, t)}</p>
      <JobProgressBar percent={job.phase === 'download' || countsWays ? percent : null} />
    </>
  )
}

function ImportJobProgress({ job, percent, t }: JobProgressProps) {
  if (job.status !== 'running') return null
  return (
    <>
      {job.phase && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
          {getJobMessageLabel(job) ?? getJobPhaseLabel(job.phase)}
        </p>
      )}
      <JobProgressBar percent={percent} />
      <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-0.5">
        {t('jobs.phaseProgress', {
          current: job.progress_current + 1,
          total: job.progress_total,
          elapsed: formatElapsed(job.started_at, t),
        })}
      </p>
    </>
  )
}

function standardProgressLabel(job: ActiveJob, percent: number, t: JobTranslator): string {
  if (job.job_type === 'tile_build' && job.phase?.startsWith('landmarks:')) return getJobPhaseLabel(job.phase)
  const key = COUNT_LABELS.get(job.job_type)
  return key ? t(key, { current: job.progress_current, total: job.progress_total }) : `${percent}%`
}

function standardStatusText(job: ActiveJob, percent: number | null, t: JobTranslator): string {
  if (job.status === 'running') {
    if (percent === null) return getJobMessageLabel(job) ?? formatElapsed(job.started_at, t)
    return t('jobs.progressWithElapsed', {
      progress: standardProgressLabel(job, percent, t),
      elapsed: formatElapsed(job.started_at, t),
    })
  }
  if (job.status === 'completed' || job.status === 'failed') {
    return getJobMessageLabel(job) ?? getJobStatusLabel(job.status)
  }
  return getJobStatusLabel(job.status)
}

function StandardJobProgress({ job, percent, t }: JobProgressProps) {
  const phaseLabel = getJobRowPhaseLabel(job)
  return (
    <>
      {phaseLabel && <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">{phaseLabel}</p>}
      {job.status === 'running' && <JobProgressBar percent={percent} />}
      <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-0.5">{standardStatusText(job, percent, t)}</p>
    </>
  )
}

export function ActiveJobProgress({ job, t }: { job: ActiveJob; t: JobTranslator }) {
  const percent = job.progress_total > 0 ? Math.round((job.progress_current / job.progress_total) * 100) : null
  switch (job.job_type) {
    case 'osm_import':
    case 'osm_enrichment':
      return <OSMJobProgress job={job} percent={percent} t={t} />
    case 'data_import':
      return <ImportJobProgress job={job} percent={percent} t={t} />
    default:
      return <StandardJobProgress job={job} percent={percent} t={t} />
  }
}
