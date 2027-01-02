import { useEffect, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { useClickOutside } from '@/hooks/useClickOutside'
import { isImportJobTerminal } from '@/hooks/useImportJobPolling'
import { useUser } from '@/providers/UserProvider'
import { useTranslation } from 'react-i18next'
import { useToast } from '@/lib/toast'
import { cancelTaskRun, cancelUserTaskRun } from '@/api/tasks'
import { getCancelErrorToast } from '@/lib/taskLabels'

import { RefreshCw, Check, X, Ban } from 'lucide-react'
import { getJobStatusLabel, getJobTypeLabel, isSegmentRecalculationJob } from '@/lib/jobLabels'
import { useActiveJobs, useActiveJobTransitions } from '@/lib/useActiveJobs'
import type { ActiveJob } from '@/lib/useActiveJobs'
import { useJobStream } from '@/lib/useJobStream'
import { useEnrichmentProgress, ENRICHMENT_MODULES, type EnrichmentActivityProgress } from '@/lib/useEnrichmentProgress'
import { getEnrichmentModuleLabel } from '@/lib/enrichmentModuleLabels'
import { ActiveJobProgress, JobProgressBar } from './ActiveJobProgress'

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

const IMPORT_SOURCES: Partial<Record<ActiveJob['job_type'], string>> = {
  garmin_import: 'garmin',
  strava_import: 'strava',
  komoot_import: 'komoot',
}

/**
 * The page that shows a job: the progress of a running import, the history for one
 * that ended. Undefined without a page and for the job of another account.
 */
export function jobPage(
  job: Pick<ActiveJob, 'id' | 'job_type' | 'status' | 'user_id'>,
  viewer: JobViewer,
): string | undefined {
  if (!viewer.userId || job.user_id !== viewer.userId) return undefined
  // The connection shows its state at any time.
  if (job.job_type === 'garmin.fetch') return '/imports?source=garmin'
  const source = IMPORT_SOURCES[job.job_type]
  if (!source) return undefined
  return isImportJobTerminal(job.status)
    ? '/imports?view=history'
    : `/imports?source=${source}&job=${encodeURIComponent(job.id)}`
}

export function JobRow({ job, viewer, onOpen }: { job: ActiveJob; viewer: JobViewer; onOpen?: () => void }) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  // 'pending' while the request is in flight, 'requested' once the server took it.
  const [cancelState, setCancelState] = useState<'idle' | 'pending' | 'requested'>('idle')
  const cancelRequested = cancelState === 'requested' || job.cancel_requested === true
  const cancelRoute = jobCancelRoute(job, viewer)
  const isOSMJob = job.job_type === 'osm_import' || job.job_type === 'osm_enrichment'
  const isSegmentRecalculation = isSegmentRecalculationJob(job)

  const label = isSegmentRecalculation
    ? t('jobs.segmentEntity', { name: job.entity_name ?? t('jobs.segmentFallback') })
    : getJobTypeLabel(job.job_type)

  const page = jobPage(job, viewer)
  const content = (
    <>
      <p className="text-xs font-medium text-neutral-800 dark:text-neutral-200 truncate">
        {label}
        {isOSMJob && job.entity_name && <span className="font-normal text-neutral-400"> ({job.entity_name})</span>}
      </p>

      <ActiveJobProgress job={job} t={t} />
    </>
  )

  return (
    <div className="flex items-center gap-3 py-2 border-b border-neutral-100 dark:border-neutral-800 last:border-0">
      <div className="flex-shrink-0">
        {job.status === 'running' && <RefreshCw size={13} className="animate-spin text-accent-DEFAULT" />}
        {job.status === 'completed' && <Check size={13} className="text-green-500" />}
        {job.status === 'failed' && <X size={13} className="text-red-500" />}
        {job.status === 'cancelled' && <Ban size={13} className="text-neutral-400" />}
      </div>
      {page ? (
        <Link
          to={page}
          onClick={onOpen}
          className="-mx-1 flex-1 min-w-0 rounded px-1 hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT transition-colors"
        >
          {content}
        </Link>
      ) : (
        <div className="flex-1 min-w-0">{content}</div>
      )}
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
        <JobProgressBar percent={pct} />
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
                  <JobRow key={job.id} job={job} viewer={viewer} onOpen={() => setOpen(false)} />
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
                  <JobRow key={job.id} job={job} viewer={viewer} onOpen={() => setOpen(false)} />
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
