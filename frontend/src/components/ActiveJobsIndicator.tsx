import { useEffect, useRef, useState } from 'react'
import { useClickOutside } from '@/hooks/useClickOutside'
import { useUser } from '@/providers/UserProvider'
import { useTranslation } from 'react-i18next'
import { useToast } from '@/lib/toast'
import { cancelTaskRun, cancelUserTaskRun } from '@/api/tasks'
import { getCancelErrorToast } from '@/lib/taskLabels'

function formatCount(n: number): string {
  if (n >= 1_000_000) return `${fmtNumber(n / 1_000_000, 1)}M`
  if (n >= 1_000) return `${fmtNumber(n / 1_000, 1)}k`
  return String(n)
}
import { RefreshCw, Check, X, Ban } from 'lucide-react'
import {
  getJobMessageLabel,
  getJobPhaseLabel,
  getJobRowPhaseLabel,
  getJobStatusLabel,
  getJobTypeLabel,
} from '@/lib/jobLabels'
import { useActiveJobs, useActiveJobTransitions } from '@/lib/useActiveJobs'
import type { ActiveJob } from '@/lib/useActiveJobs'
import { useJobStream } from '@/lib/useJobStream'
import { useEnrichmentProgress, ENRICHMENT_MODULES, type EnrichmentActivityProgress } from '@/lib/useEnrichmentProgress'
import { getEnrichmentModuleLabel } from '@/lib/enrichmentModuleLabels'
import { fmtNumber } from '@/lib/format'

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

/** The signed-in user looking at the jobs popover. */
export interface JobViewer {
  userId: string | undefined
  isAdmin: boolean
}

/**
 * How the viewer may cancel a job, or null when not at all: the owner of a
 * running cancellable job cancels it through the user endpoint, an admin
 * cancels every other one (also system jobs) through the admin endpoint.
 */
export function jobCancelRoute(
  job: Pick<ActiveJob, 'status' | 'cancellable' | 'user_id'>,
  viewer: JobViewer,
): 'owner' | 'admin' | null {
  if (job.status !== 'running' || job.cancellable !== true) return null
  if (viewer.userId && job.user_id === viewer.userId) return 'owner'
  return viewer.isAdmin ? 'admin' : null
}

export function JobRow({ job, viewer }: { job: ActiveJob; viewer: JobViewer }) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  // 'pending' while the request is in flight, 'requested' once the server took it.
  const [cancelState, setCancelState] = useState<'idle' | 'pending' | 'requested'>('idle')
  const cancelRequested = cancelState === 'requested' || job.cancel_requested === true
  const cancelRoute = jobCancelRoute(job, viewer)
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
                : job.job_type === 'activity_recompute_all' || job.job_type === 'activity_recompute'
                  ? t('jobs.progress.activities', { current: job.progress_current, total: job.progress_total })
                  : job.job_type === 'fusion_queue_compute'
                    ? t('jobs.progress.recordingPairs', { current: job.progress_current, total: job.progress_total })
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
  const rowPhaseLabel = getJobRowPhaseLabel(job)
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
        {job.status === 'cancelled' && <Ban size={13} className="text-neutral-400" />}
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
            {rowPhaseLabel && <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">{rowPhaseLabel}</p>}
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
      {cancelRoute &&
        (cancelRequested ? (
          <span className="flex-shrink-0 text-xs text-neutral-400 dark:text-neutral-500" aria-live="polite">
            {t('tasks.cancel.requested')}
          </span>
        ) : (
          <button
            type="button"
            disabled={cancelState === 'pending'}
            onClick={async e => {
              e.stopPropagation()
              setCancelState('pending')
              try {
                if (cancelRoute === 'owner') await cancelUserTaskRun(job.id)
                else await cancelTaskRun(job.id)
                setCancelState('requested')
                addToast({ type: 'info', title: t('tasks.cancel.requested') })
              } catch (err) {
                setCancelState('idle')
                addToast(getCancelErrorToast(err))
              }
            }}
            className="flex-shrink-0 p-1 rounded hover:bg-red-100 dark:hover:bg-red-900/30 text-neutral-400 hover:text-red-500 cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
            title={t('jobs.cancelJob')}
            aria-label={t('jobs.cancelJob')}
          >
            <X size={12} aria-hidden="true" />
          </button>
        ))}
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

export function sortActiveJobsForDisplay(jobs: ActiveJob[]): ActiveJob[] {
  return [...jobs].sort((a, b) => {
    const aRunning = a.status === 'running'
    const bRunning = b.status === 'running'
    if (aRunning !== bRunning) {
      return aRunning ? -1 : 1
    }
    const tsA = Date.parse(aRunning ? a.started_at : (a.finished_at ?? a.started_at)) || 0
    const tsB = Date.parse(bRunning ? b.started_at : (b.finished_at ?? b.started_at)) || 0
    if (tsA !== tsB) {
      return tsB - tsA
    }
    const startA = Date.parse(a.started_at) || 0
    const startB = Date.parse(b.started_at) || 0
    if (startA !== startB) {
      return startB - startA
    }
    return a.id.localeCompare(b.id)
  })
}

export function isEnrichmentRunning(entry: EnrichmentActivityProgress): boolean {
  const vals = Object.values(entry.modules)
  return vals.some(s => s === 'running' || s === 'pending') && vals.some(s => s !== 'pending')
}

export function isEnrichmentActive(entry: EnrichmentActivityProgress): boolean {
  const vals = Object.values(entry.modules)
  return vals.some(s => s === 'running' || s === 'pending')
}

export default function ActiveJobsIndicator() {
  const { t } = useTranslation()
  const { user, isAdmin } = useUser()
  const viewer: JobViewer = { userId: user?.user_id, isAdmin }
  useJobStream(user?.user_id ?? '')
  const { jobs, loaded, isAnyActive } = useActiveJobs()
  useActiveJobTransitions(loaded ? jobs : undefined)
  const [open, setOpen] = useState(false)
  const ref = useRef<HTMLDivElement>(null)

  const enrichmentMap = useEnrichmentProgress(activities => activities)
  const enrichmentEntries = Array.from(enrichmentMap.values())
  const activeEnrichments = enrichmentEntries.filter(isEnrichmentActive)
  const finishedEnrichments = enrichmentEntries.filter(e => !isEnrichmentActive(e))
  const hasEnrichment = enrichmentEntries.length > 0
  const runningEnrichmentCount = enrichmentEntries.filter(isEnrichmentRunning).length

  // Close on outside click.
  useClickOutside(ref, () => setOpen(false), open)

  // Reset popover open state when the indicator hides so it does not reopen
  // unprompted when the next job starts.
  const isEmpty = !isAnyActive && jobs.length === 0 && !hasEnrichment
  useEffect(() => {
    if (isEmpty && open) {
      setOpen(false)
    }
  }, [isEmpty, open])

  // Hide when there are no active or recently completed jobs.
  if (isEmpty) return null

  const sortedJobs = sortActiveJobsForDisplay(jobs)
  const runningJobs = sortedJobs.filter(j => j.status === 'running')
  const recentJobs = sortedJobs.filter(j => j.status !== 'running')
  const runningJobCount = runningJobs.length
  const totalRunning = runningJobCount + runningEnrichmentCount
  const hasActiveSection = activeEnrichments.length > 0 || runningJobs.length > 0
  const hasRecentSection = finishedEnrichments.length > 0 || recentJobs.length > 0
  const showSectionHeaders = hasActiveSection && hasRecentSection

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
        <div className="absolute right-0 top-full mt-1 w-72 max-w-[calc(100vw-2rem)] max-h-[min(24rem,70vh)] flex flex-col rounded-xl border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 shadow-lg z-50 overflow-hidden">
          <div className="px-3 pt-3 pb-2 border-b border-neutral-100 dark:border-neutral-800 shrink-0">
            <p className="text-xs font-semibold text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">
              {t('jobs.panelTitle')}
            </p>
          </div>

          <div className="min-h-0 flex-1 overflow-y-auto px-3 py-1.5">
            {hasActiveSection && (
              <div>
                {showSectionHeaders && (
                  <p className="text-[10px] font-semibold text-neutral-400 dark:text-neutral-500 uppercase tracking-wide pt-1 pb-0.5">
                    {t('jobs.sectionRunning')}
                  </p>
                )}
                {activeEnrichments.map(entry => (
                  <EnrichmentRow key={entry.activityId} entry={entry} />
                ))}
                {runningJobs.map(job => (
                  <JobRow key={job.id} job={job} viewer={viewer} />
                ))}
              </div>
            )}

            {hasRecentSection && (
              <div
                className={showSectionHeaders ? 'mt-2 pt-2 border-t border-neutral-100 dark:border-neutral-800' : ''}
              >
                {showSectionHeaders && (
                  <p className="text-[10px] font-semibold text-neutral-400 dark:text-neutral-500 uppercase tracking-wide pb-0.5">
                    {t('jobs.sectionRecent')}
                  </p>
                )}
                {finishedEnrichments.map(entry => (
                  <EnrichmentRow key={entry.activityId} entry={entry} />
                ))}
                {recentJobs.map(job => (
                  <JobRow key={job.id} job={job} viewer={viewer} />
                ))}
              </div>
            )}

            {jobs.length === 0 && !hasEnrichment && (
              <p className="text-xs text-neutral-400 dark:text-neutral-500 py-2">{t('jobs.noneRunning')}</p>
            )}
          </div>
        </div>
      )}
    </div>
  )
}
