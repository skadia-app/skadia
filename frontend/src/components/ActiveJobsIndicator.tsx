import { useState, useRef } from 'react'
import { useClickOutside } from '@/hooks/useClickOutside'
import { useUser } from '@/providers/UserProvider'
import { useTranslation } from 'react-i18next'

function formatCount(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`
  return String(n)
}
import { RefreshCw, Check, X } from 'lucide-react'
import { getJobMessageLabel, getJobPhaseLabel, getJobStatusLabel, getJobTypeLabel } from '@/lib/jobLabels'
import { useActiveJobs } from '@/lib/useActiveJobs'
import type { ActiveJob } from '@/lib/useActiveJobs'
import { useJobStream } from '@/lib/useJobStream'
import { useEnrichmentProgress, ENRICHMENT_MODULES, type EnrichmentActivityProgress } from '@/lib/useEnrichmentProgress'
import { getEnrichmentModuleLabel } from '@/lib/enrichmentModuleLabels'

interface JobTranslator {
  (key: string): string
  (key: string, options: Record<string, unknown>): string
}

function formatElapsed(startedAt: string, t: JobTranslator): string {
  const diff = Date.now() - new Date(startedAt).getTime()
  const mins = Math.floor(diff / 60000)
  if (mins < 1) return t('jobs.elapsed.justStarted')
  const hours = Math.floor(mins / 60)
  const remainMins = mins % 60
  if (hours === 0) return t('jobs.elapsed.minutes', { count: mins })
  return t('jobs.elapsed.hoursMinutes', { hours, minutes: remainMins.toString().padStart(2, '0') })
}

function JobRow({ job }: { job: ActiveJob }) {
  const { t } = useTranslation()
  const isOSMJob = job.job_type === 'osm_import' || job.job_type === 'osm_enrichment'
  const isDataImport =
    job.job_type === 'garmin_import' || job.job_type === 'strava_import' || job.job_type === 'komoot_import'
  const isGDPRImport = job.job_type === 'data_import'
  const isSegmentRecalculation = job.job_type === 'segment_recompute' || job.job_type === 'segment_recalculation'

  const label = isSegmentRecalculation
    ? t('jobs.segmentEntity', { name: job.entity_name ?? t('jobs.segmentFallback') })
    : getJobTypeLabel(job.job_type)

  const isEnrichmentWithProgress = job.job_type === 'osm_enrichment' && job.progress_total > 100
  const pct =
    (!isOSMJob || isEnrichmentWithProgress) && job.progress_total > 0
      ? Math.round((job.progress_current / job.progress_total) * 100)
      : null

  const subLabel =
    !isOSMJob && !isDataImport && job.status === 'running' && job.progress_total > 0
      ? isSegmentRecalculation
        ? t('jobs.progress.activitiesRecompute', { current: job.progress_current, total: job.progress_total })
        : job.job_type === 'photo_preview_recompute' || job.job_type === 'photo_thumb_recompute'
          ? t('jobs.progress.photosProcessed', { current: job.progress_current, total: job.progress_total })
          : job.job_type === 'photo_clip_embed' || job.job_type === 'photo_embed_backfill'
            ? t('jobs.progress.photosIndexed', { current: job.progress_current, total: job.progress_total })
            : job.job_type === 'phash_backfill'
              ? t('jobs.progress.photosAnalyzed', { current: job.progress_current, total: job.progress_total })
              : job.job_type === 'tile_build'
                ? job.phase?.startsWith('landmarks:')
                  ? getJobPhaseLabel(job.phase)
                  : t('jobs.progress.tiles', { current: job.progress_current, total: job.progress_total })
                : job.job_type === 'activity_recompute_all' ||
                    job.job_type === 'activity_recompute' ||
                    job.job_type === 'fusion_queue_compute'
                  ? t('jobs.progress.activities', { current: job.progress_current, total: job.progress_total })
                  : `${Math.round((job.progress_current / job.progress_total) * 100)}%`
      : (job.job_type === 'garmin_import' || job.job_type === 'strava_import') &&
          job.status === 'running' &&
          job.progress_total > 0
        ? t('jobs.progress.categories', { current: job.progress_current, total: job.progress_total })
        : job.job_type === 'komoot_import' && job.status === 'running' && job.progress_total > 0
          ? t('jobs.progress.tours', { current: job.progress_current, total: job.progress_total })
          : null

  const downloadPct =
    isOSMJob && job.phase === 'download' && job.progress_total > 0
      ? Math.round((job.progress_current / job.progress_total) * 100)
      : null

  const isEnrichmentJob = job.job_type === 'osm_enrichment'
  const structuredMessage = getJobMessageLabel(job)

  // Enrichment subLabel: show formatted progress (e.g., "4.4k / 4.5M ways")
  const enrichmentSubLabel = isEnrichmentWithProgress
    ? t('jobs.progress.ways', { current: formatCount(job.progress_current), total: formatCount(job.progress_total) })
    : null

  const phaseLabel =
    structuredMessage ??
    (isEnrichmentJob
      ? job.phase
        ? getJobPhaseLabel(job.phase)
        : null
      : job.phase
        ? getJobPhaseLabel(job.phase)
        : null)

  return (
    <div className="flex items-center gap-3 py-2 border-b border-neutral-100 dark:border-neutral-800 last:border-0">
      <div className="flex-shrink-0">
        {job.status === 'running' && <RefreshCw size={13} className="animate-spin text-accent-DEFAULT" />}
        {job.status === 'completed' && <Check size={13} className="text-green-500" />}
        {job.status === 'failed' && <X size={13} className="text-red-500" />}
      </div>
      <div className="flex-1 min-w-0">
        <p className="text-xs font-medium text-neutral-800 dark:text-neutral-200 truncate">
          {label}
          {isOSMJob && job.entity_name && <span className="font-normal text-neutral-400"> ({job.entity_name})</span>}
        </p>

        {/* OSM import/enrichment phase display. */}
        {isOSMJob && job.status === 'running' && (
          <>
            {phaseLabel && <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">{phaseLabel}</p>}
            {enrichmentSubLabel && (
              <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">{enrichmentSubLabel}</p>
            )}
            <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-0.5">{formatElapsed(job.started_at, t)}</p>
            {downloadPct !== null || pct !== null ? (
              <div className="mt-1 h-1 bg-neutral-100 dark:bg-neutral-700 rounded-full overflow-hidden">
                <div
                  className="h-full bg-accent-DEFAULT rounded-full transition-all duration-500"
                  style={{ width: `${downloadPct ?? pct}%` }}
                />
              </div>
            ) : (
              <div className="mt-1 h-1 bg-neutral-100 dark:bg-neutral-700 rounded-full overflow-hidden relative">
                <div
                  className="h-full w-full rounded-full bg-accent-DEFAULT/40 animate-[shimmer_1.5s_ease-in-out_infinite]"
                  style={{
                    backgroundImage:
                      'linear-gradient(90deg, transparent 0%, var(--color-accent-DEFAULT) 50%, transparent 100%)',
                    backgroundSize: '200% 100%',
                  }}
                />
              </div>
            )}
          </>
        )}

        {/* GDPR data import phase progress. */}
        {isGDPRImport && job.status === 'running' && (
          <>
            {job.phase && (
              <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
                {phaseLabel ?? t('jobs.phase.generic')}
              </p>
            )}
            <div className="mt-1 h-1 bg-neutral-100 dark:bg-neutral-700 rounded-full overflow-hidden">
              {job.progress_total > 0 ? (
                <div
                  className="h-full bg-accent-DEFAULT rounded-full transition-all duration-500"
                  style={{ width: `${Math.round((job.progress_current / job.progress_total) * 100)}%` }}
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
            <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-0.5">
              {t('jobs.phaseProgress', {
                current: job.progress_current + 1,
                total: job.progress_total,
                elapsed: formatElapsed(job.started_at, t),
              })}
            </p>
          </>
        )}

        {/* Standard job progress bar and sub-label. */}
        {!isOSMJob && !isGDPRImport && (
          <>
            {job.status === 'running' && (
              <div className="mt-1 h-1 bg-neutral-100 dark:bg-neutral-700 rounded-full overflow-hidden relative">
                {pct !== null ? (
                  <div
                    className="h-full bg-accent-DEFAULT rounded-full transition-all duration-500"
                    style={{ width: `${pct}%` }}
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
            )}
            <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-0.5">
              {job.status === 'running'
                ? subLabel
                  ? t('jobs.progressWithElapsed', { progress: subLabel, elapsed: formatElapsed(job.started_at, t) })
                  : (structuredMessage ?? formatElapsed(job.started_at, t))
                : job.status === 'completed'
                  ? (structuredMessage ?? getJobStatusLabel('completed'))
                  : job.status === 'failed'
                    ? (structuredMessage ?? getJobStatusLabel('failed'))
                    : getJobStatusLabel(job.status)}
            </p>
          </>
        )}

        {/* Completed/error state for OSM jobs. */}
        {isOSMJob && job.status !== 'running' && (
          <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-0.5">
            {structuredMessage ?? getJobStatusLabel(job.status)}
          </p>
        )}
      </div>
      {isOSMJob && job.status === 'running' && (
        <button
          onClick={async e => {
            e.stopPropagation()
            try {
              const { apiClient } = await import('@/api/client')
              await apiClient(`/admin/osm-import/cancel/${job.id}`, { method: 'POST' })
            } catch (err) {
              console.error('Cancel job failed:', err)
            }
          }}
          className="flex-shrink-0 p-1 rounded hover:bg-red-100 dark:hover:bg-red-900/30 text-neutral-400 hover:text-red-500 cursor-pointer transition-colors"
          title={t('jobs.cancelImport')}
        >
          <X size={12} />
        </button>
      )}
    </div>
  )
}

function EnrichmentRow({ entry }: { entry: EnrichmentActivityProgress }) {
  const { t } = useTranslation()
  const doneCount = Object.values(entry.modules).filter(s => s === 'done').length
  const errorCount = Object.values(entry.modules).filter(s => s === 'error').length
  const total = ENRICHMENT_MODULES.length
  const pct = Math.round(((doneCount + errorCount) / total) * 100)
  const currentModule = ENRICHMENT_MODULES.find(m => entry.modules[m] === 'running')
  const allDone = doneCount + errorCount === total

  return (
    <div className="flex items-center gap-3 py-2 border-b border-neutral-100 dark:border-neutral-800 last:border-0">
      <div className="flex-shrink-0">
        {allDone ? (
          errorCount > 0 ? (
            <X size={13} className="text-amber-500" />
          ) : (
            <Check size={13} className="text-green-500" />
          )
        ) : (
          <RefreshCw size={13} className="animate-spin text-accent-DEFAULT" />
        )}
      </div>
      <div className="flex-1 min-w-0">
        <p className="text-xs font-medium text-neutral-800 dark:text-neutral-200 truncate">
          {t('jobs.enrichment.activityTitle', { id: entry.activityId.slice(0, 8) })}
        </p>
        <div className="flex flex-wrap gap-0.5 mt-1">
          {ENRICHMENT_MODULES.map(m => {
            const s = entry.modules[m]
            return (
              <span
                key={m}
                className={`inline-block w-2 h-2 rounded-full ${
                  s === 'done'
                    ? 'bg-green-500'
                    : s === 'running'
                      ? 'bg-accent-DEFAULT animate-pulse'
                      : s === 'error'
                        ? 'bg-red-500'
                        : 'bg-neutral-300 dark:bg-neutral-600'
                }`}
                title={`${getEnrichmentModuleLabel(m)}: ${t(`jobs.enrichment.status.${s}`)}`}
              />
            )
          })}
        </div>
        <div className="mt-1 h-1 bg-neutral-100 dark:bg-neutral-700 rounded-full overflow-hidden">
          <div
            className="h-full bg-accent-DEFAULT rounded-full transition-all duration-500"
            style={{ width: `${pct}%` }}
          />
        </div>
        <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-0.5">
          {allDone
            ? errorCount > 0
              ? t('jobs.enrichment.doneWithErrors', { count: errorCount })
              : getJobStatusLabel('completed')
            : currentModule
              ? t('jobs.enrichment.currentModule', {
                  done: doneCount,
                  total,
                  module: getEnrichmentModuleLabel(currentModule),
                })
              : t('jobs.enrichment.moduleProgress', { done: doneCount, total })}
        </p>
      </div>
    </div>
  )
}

export default function ActiveJobsIndicator() {
  const { t } = useTranslation()
  const { user } = useUser()
  useJobStream(user?.user_id ?? '')
  const { jobs, isAnyActive } = useActiveJobs()
  const [open, setOpen] = useState(false)
  const ref = useRef<HTMLDivElement>(null)

  const enrichmentMap = useEnrichmentProgress(activities => activities)
  const enrichmentEntries = Array.from(enrichmentMap.values())
  const hasEnrichment = enrichmentEntries.length > 0
  const runningEnrichmentCount = enrichmentEntries.filter(e => {
    const vals = Object.values(e.modules)
    return vals.some(s => s === 'running' || s === 'pending') && vals.some(s => s !== 'pending')
  }).length

  // Close on outside click.
  useClickOutside(ref, () => setOpen(false), open)

  // Hide when there are no active or recently completed jobs.
  if (!isAnyActive && jobs.length === 0 && !hasEnrichment) return null

  const runningJobCount = jobs.filter(j => j.status === 'running').length
  const totalRunning = runningJobCount + runningEnrichmentCount

  return (
    <div ref={ref} className="relative">
      <button
        onClick={() => setOpen(prev => !prev)}
        className="flex items-center gap-1.5 px-2 py-1.5 rounded-lg text-neutral-500 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer transition-colors text-xs"
        title={t('jobs.runningJobs')}
      >
        <RefreshCw
          size={14}
          className={
            isAnyActive || runningEnrichmentCount > 0 ? 'animate-spin text-accent-DEFAULT' : 'text-neutral-400'
          }
        />
        {totalRunning > 0 && <span className="text-accent-DEFAULT font-medium tabular-nums">{totalRunning}</span>}
      </button>

      {open && (
        <div className="absolute right-0 top-full mt-1 w-64 rounded-xl border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 shadow-lg z-50 p-3">
          <p className="text-xs font-semibold text-neutral-500 dark:text-neutral-400 uppercase tracking-wide mb-2">
            {t('jobs.panelTitle')}
          </p>

          {enrichmentEntries.map(entry => (
            <EnrichmentRow key={entry.activityId} entry={entry} />
          ))}

          {jobs.map(job => (
            <JobRow key={job.id} job={job} />
          ))}

          {jobs.length === 0 && !hasEnrichment && (
            <p className="text-xs text-neutral-400 dark:text-neutral-500">{t('jobs.noneRunning')}</p>
          )}
        </div>
      )}
    </div>
  )
}
