import { useEffect, useId, useRef, useState } from 'react'
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { useToast } from '@/lib/toast'
import { Link, useSearchParams } from 'react-router-dom'
import { fmtDateCompact, formatList } from '@/lib/format'
import { fetchActivities, fetchRecomputeStatus, startRecomputeAll } from '@/api/activities'
import type { RecomputeStartResult, RecomputeStatus, RecomputeWaitingStatus, ReprocessFilter } from '@/api/activities'
import {
  deleteUserTaskSchedule,
  fetchUserTaskSchedules,
  fetchUserTasks,
  RECOMPUTE_TASK_KEY,
  USER_TASK_SCHEDULES_QUERY_KEY,
  type UserScheduleParams,
} from '@/api/tasks'
import type { Activity } from '@/api/types'
import {
  findRunningValueCheckJob,
  MAX_VALUE_RUN_ACTIVITY_IDS,
  startValueCheckRun,
  type ValueCheckRunFilter,
  type ValueCheckRunRequest,
  valueCheckRunErrorKey,
} from '@/api/valueCheck'
import { sportLabel } from '@/lib/sportTaxonomy'
import { displayActivityTitle } from '@/lib/activityTitle'
import {
  availableReprocessScopeKeys,
  DEFAULT_SCOPES,
  toBackendScope,
  toggleScopeKey,
  VALUE_CHECK_SCOPE,
  WORKSHOP_SCOPE_KEYS,
  type AnyReprocessKey,
} from '@/lib/reprocessScopes'
import { reprocessScopeLabelKey, ScopeCheckboxList, skippedScopesText } from '@/components/ScopeCheckboxList'
import { ValueCheckRunDialog } from '@/components/workshop/ValueCheckRunDialog'
import { linkButtonXs } from '@/components/activity/valueCheckStyles'
import { useCapabilities } from '@/hooks/useCapabilities'
import { useOpenValueReviewCount } from '@/hooks/useOpenValueReviewCount'
import { type ValueCheckRunStart, useValueCheckRun } from '@/hooks/useActivityValueCheck'
import { useActiveJobs } from '@/lib/useActiveJobs'
import { useEnrichmentSettings } from '@/lib/useEnrichmentSettings'
import { valueCheckCountLines } from '@/lib/valueCheckCounts'
import { isSupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import PlanRecomputeDialog from '@/components/tasks/PlanRecomputeDialog'
import TaskScheduleEditor from '@/pages/settings/TaskScheduleEditor'
import { useCurrentUserId } from '@/providers/UserProvider'
import {
  formatDueTime,
  getRecomputeStartErrorText,
  getRunMessage,
  getSkipReasonText,
  getTaskApiErrorText,
} from '@/lib/taskLabels'
import { browserTimeZone, type ScheduleFrequency } from '@/lib/taskSchedule'

type ReprocessMode = 'all' | 'selection'
const SELECTION_PAGE_SIZE = 100
const NO_DISABLED_SCOPES: ReadonlySet<string> = new Set()

/** Status refresh while a started recompute waits for a worker or runs. */
export const RECOMPUTE_STATUS_POLL_MS = 2000

/** Retry rhythm after a failed status refresh of a recompute that was active. */
export const RECOMPUTE_STATUS_ERROR_POLL_MS = 30_000

/** Users plan recurring recomputes weekly or monthly, or without a time (rules and manual starts), where offered. */
const RECURRING_FREQUENCIES: readonly ScheduleFrequency[] = ['weekly', 'monthly', 'manual']

/** Which recompute the page follows: one started here (`scheduleId`), or the user's latest. */
type Tracking = { scheduleId?: string } | null

type PlanState = { kind: 'once' | 'recurring'; params: UserScheduleParams } | null

function isActive(status: RecomputeStatus | undefined): boolean {
  return status?.status === 'waiting' || status?.status === 'running'
}

/** A run that ended, however it ended. */
function isFinished(status: RecomputeStatus | undefined): boolean {
  return status?.status === 'completed' || status?.status === 'failed' || status?.status === 'skipped'
}

const secondaryButtonClass =
  'px-3 py-2 rounded-lg text-sm border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer'

export default function WorkshopReprocessPage() {
  const { t, i18n } = useTranslation()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  const idBase = useId()
  const [mode, setMode] = useState<ReprocessMode>('all')
  const [sportFilter, setSportFilter] = useState('')
  const [formatFilter, setFormatFilter] = useState('')
  const [afterFilter, setAfterFilter] = useState('')
  const [beforeFilter, setBeforeFilter] = useState('')
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set())
  const [search, setSearch] = useState('')
  const [showConfirm, setShowConfirm] = useState(false)
  const [tracking, setTracking] = useState<Tracking>(null)
  const [plan, setPlan] = useState<PlanState>(null)
  // A `scope` parameter naming the value check (the Workshop card) starts with it selected.
  const [searchParams] = useSearchParams()
  const [scope, setScope] = useState<Set<AnyReprocessKey>>(
    () => new Set(searchParams.get('scope') === VALUE_CHECK_SCOPE ? [VALUE_CHECK_SCOPE] : DEFAULT_SCOPES),
  )
  const { count: openValueReviews } = useOpenValueReviewCount()
  const searchQuery = search.trim()
  const { data: capabilities } = useCapabilities()
  const availableScopeKeys = availableReprocessScopeKeys(capabilities)
  const selectedScopeKeys = toBackendScope(scope, availableScopeKeys)
  // The value re-check runs alone: the other scopes are disabled (their
  // selection kept for when it is deselected) and the start opens its preview.
  const valueCheckMode = scope.has(VALUE_CHECK_SCOPE)
  const disabledScopeKeys = valueCheckMode ? new Set<string>(availableScopeKeys) : NO_DISABLED_SCOPES
  const [runDialogOpen, setRunDialogOpen] = useState(false)
  const previewButtonRef = useRef<HTMLButtonElement>(null)
  const reopenButtonRef = useRef<HTMLButtonElement>(null)
  const runDialogWasOpenRef = useRef(false)
  // The preview button is disabled while the request is pending, so it has
  // lost focus by the time the dialog opens and the dialog cannot hand focus
  // back to it. On close, focus goes to the status row's open button (a run
  // still going) or to the preview button.
  useEffect(() => {
    if (runDialogOpen) {
      runDialogWasOpenRef.current = true
      return
    }
    if (!runDialogWasOpenRef.current) return
    runDialogWasOpenRef.current = false
    ;(reopenButtonRef.current ?? previewButtonRef.current)?.focus()
  }, [runDialogOpen])
  const { settings: enrichmentSettings } = useEnrichmentSettings()

  const {
    data: activitiesData,
    fetchNextPage,
    hasNextPage,
    isFetchingNextPage,
    isLoading: activitiesLoading,
  } = useInfiniteQuery({
    queryKey: ['activities-for-reprocess', searchQuery],
    queryFn: ({ pageParam }) =>
      fetchActivities(
        pageParam as string | undefined,
        SELECTION_PAGE_SIZE,
        undefined,
        undefined,
        searchQuery ? { search: searchQuery } : undefined,
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: lastPage => lastPage.next_cursor ?? undefined,
    enabled: mode === 'selection',
  })

  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const userId = useCurrentUserId()

  // The recompute this page follows. Without a start here it shows the
  // user's latest one while it waits or runs (e.g. after coming back).
  // Nothing polls while no recompute is active: one that starts later (a
  // schedule, a map update) refreshes this query (see useActiveJobs).
  const statusQuery = useQuery({
    queryKey: ['recompute-status', userId, tracking?.scheduleId ?? 'latest'],
    queryFn: () => fetchRecomputeStatus(tracking?.scheduleId),
    refetchInterval: query => {
      if (!isActive(query.state.data)) return false
      return query.state.status === 'error' ? RECOMPUTE_STATUS_ERROR_POLL_MS : RECOMPUTE_STATUS_POLL_MS
    },
    staleTime: 0,
    retry: false,
  })
  // After a failed refresh the last answer is out of date: do not show it as
  // current, say that the state is unknown and try again, slowly.
  const statusFailed = statusQuery.isError
  const recomputeStatus = statusFailed ? undefined : statusQuery.data
  const recomputeActive = isActive(recomputeStatus)
  const showStatus =
    recomputeStatus !== undefined && (recomputeActive || (tracking !== null && isFinished(recomputeStatus)))
  const showStatusError = statusFailed && (tracking !== null || isActive(statusQuery.data))

  // Minimum rhythm and timing kinds of the recompute users schedule.
  const { data: userTasks } = useQuery({
    queryKey: ['user-tasks', userId],
    queryFn: fetchUserTasks,
    retry: false,
  })
  const recomputeTask = userTasks?.find(task => task.key === RECOMPUTE_TASK_KEY)

  // A waiting direct start can be withdrawn. The user's own schedules (a
  // recurring plan, a planned one-off) must stay: the list leaves direct
  // starts out, so only a waiting schedule that is not in it is offered.
  const waitingScheduleId = recomputeStatus?.status === 'waiting' ? recomputeStatus.schedule_id : undefined
  const { data: userSchedules } = useQuery({
    queryKey: [...USER_TASK_SCHEDULES_QUERY_KEY, userId],
    queryFn: fetchUserTaskSchedules,
    enabled: waitingScheduleId !== undefined,
    retry: false,
  })
  const canWithdraw =
    waitingScheduleId !== undefined &&
    userSchedules !== undefined &&
    !userSchedules.some(schedule => schedule.id === waitingScheduleId)

  const withdraw = useMutation({
    mutationFn: (scheduleId: string) => deleteUserTaskSchedule(scheduleId),
    onSuccess: () => {
      setTracking(null)
      addToast({ type: 'info', title: t('workshopOperations.reprocess.toasts.withdrawnTitle') })
    },
    onError: err => {
      addToast({
        type: 'error',
        title: t('workshopOperations.reprocess.toasts.withdrawFailedTitle'),
        message: getTaskApiErrorText(err),
        duration: 0,
      })
    },
    // Withdrawn or not (it may have started meanwhile): the state is read again.
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: ['recompute-status'] })
      void queryClient.invalidateQueries({ queryKey: USER_TASK_SCHEDULES_QUERY_KEY })
    },
  })

  function follow(scheduleId: string | undefined) {
    setTracking({ scheduleId })
    // A status cached under the same key (e.g. the latest one) is out of date now.
    void queryClient.invalidateQueries({ queryKey: ['recompute-status', userId, scheduleId ?? 'latest'], exact: true })
  }

  const mutation = useMutation({
    mutationFn: (filter?: ReprocessFilter) => startRecomputeAll(filter),
    onSuccess: (data: RecomputeStartResult) => {
      setShowConfirm(false)
      if (data.status === 'requested') {
        follow(data.schedule_id)
        addToast({
          type: 'info',
          title: t('workshopOperations.reprocess.toasts.requestedTitle'),
          message: t('workshopOperations.reprocess.toasts.requestedMessage'),
        })
      } else {
        // One recompute per user at a time: show the one that waits or runs.
        follow(data.schedule_id)
        addToast({
          type: 'warning',
          title: t('workshopOperations.reprocess.toasts.alreadyRunningTitle'),
          message: t('workshopOperations.reprocess.toasts.alreadyRunningMessage'),
        })
      }
    },
    onError: err => {
      setShowConfirm(false)
      addToast({
        type: 'error',
        title: t('workshopOperations.reprocess.toasts.startFailedTitle'),
        message: getRecomputeStartErrorText(err) ?? getTaskApiErrorText(err),
        duration: 0,
      })
    },
  })

  function toggleScope(key: AnyReprocessKey) {
    if (valueCheckMode && key !== VALUE_CHECK_SCOPE) return
    setScope(prev => toggleScopeKey(prev, key))
  }

  // The re-check selects by the page's activity selection or filters; the
  // confirm after a preview takes the preview's selection (`fromJob`), since
  // the filters may have changed since.
  function valueCheckSelection(): Pick<ValueCheckRunRequest, 'activity_ids' | 'filter'> {
    if (mode === 'selection') return { activity_ids: Array.from(selectedIds) }
    const filter: ValueCheckRunFilter = {}
    if (sportFilter) filter.sport_types = [sportFilter]
    if (formatFilter) filter.format = formatFilter
    if (afterFilter) filter.after = new Date(afterFilter).toISOString()
    if (beforeFilter) filter.before = new Date(beforeFilter).toISOString()
    return Object.keys(filter).length > 0 ? { filter } : {}
  }

  const run = useValueCheckRun(
    ({ dryRun, fromJob }: ValueCheckRunStart) =>
      startValueCheckRun(
        fromJob ? { dry_run: false, from_job: fromJob } : { dry_run: dryRun, ...valueCheckSelection() },
      ),
    { confirmFromPreview: true },
  )
  const runPending = run.requesting || run.phase === 'checking' || run.phase === 'applying'
  const tooManySelected = mode === 'selection' && selectedIds.size > MAX_VALUE_RUN_ACTIVITY_IDS
  const valueCheckStartDisabled =
    mutation.isPending || runPending || (mode === 'selection' && (selectedIds.size === 0 || tooManySelected))

  // Re-attach once on mount to a Workshop re-check that is still running
  // (e.g. after navigating away). A device-rule run is not taken over; it
  // shows as busy only when the user starts one here.
  const { jobs: activeJobs, loaded: activeJobsLoaded } = useActiveJobs()
  const attachCheckedRef = useRef(false)
  const runPhaseRef = useRef(run.phase)
  runPhaseRef.current = run.phase
  const { attach: attachRun } = run
  useEffect(() => {
    if (attachCheckedRef.current || !activeJobsLoaded) return
    attachCheckedRef.current = true
    void findRunningValueCheckJob(activeJobs).then(job => {
      if (job?.origin !== 'workshop' || runPhaseRef.current !== 'idle') return
      attachRun(job)
    })
  }, [activeJobs, activeJobsLoaded, attachRun])

  // Outcomes of a run are toasts, also when the dialog was closed meanwhile.
  const { phase: runPhase, counts: runCounts, dryRun: runDryRun, errorCode: runErrorCode, reset: resetRun } = run
  useEffect(() => {
    if (runPhase === 'done') {
      const first = runCounts ? valueCheckCountLines(runCounts)[0] : undefined
      addToast({
        type: 'success',
        title: t('valueCheck.workshop.done'),
        message: first ? t(`valueCheck.run.count.${first.key}`, { count: first.count }) : undefined,
      })
      if (runCounts && runCounts.errors > 0) {
        addToast({ type: 'warning', title: t('valueCheck.workshop.errors', { count: runCounts.errors }), duration: 0 })
      }
    } else if (runPhase === 'cancelled') {
      addToast({
        type: 'info',
        title: t(runDryRun ? 'valueCheck.workshop.previewCancelled' : 'valueCheck.workshop.cancelled'),
      })
    } else if (runPhase === 'failed') {
      addToast({
        type: 'error',
        title: t(valueCheckRunErrorKey(runErrorCode) ?? 'valueCheck.workshop.failed'),
        duration: 0,
      })
    } else {
      return
    }
    setRunDialogOpen(false)
    resetRun()
  }, [runPhase, runCounts, runDryRun, runErrorCode, resetRun, addToast, t])

  function startValueCheckPreview() {
    setRunDialogOpen(true)
    void run.start()
  }

  function closeRunDialog() {
    setRunDialogOpen(false)
    // A running dry run or real run goes on in the background; anything else is discarded.
    if (run.phase !== 'checking' && run.phase !== 'applying') run.reset()
  }

  function buildFilter(): ReprocessFilter | undefined {
    const scopeArr = selectedScopeKeys.length > 0 ? selectedScopeKeys : undefined

    if (mode === 'selection') {
      if (selectedIds.size === 0) return undefined
      return { ids: Array.from(selectedIds), scope: scopeArr }
    }

    const filter: ReprocessFilter = {}
    if (sportFilter) filter.sport_types = [sportFilter]
    if (formatFilter) filter.format = formatFilter
    if (afterFilter) filter.after = new Date(afterFilter).toISOString()
    if (beforeFilter) filter.before = new Date(beforeFilter).toISOString()
    if (scopeArr) filter.scope = scopeArr

    return Object.keys(filter).length > 0 ? filter : undefined
  }

  const selectionIncomplete = selectedScopeKeys.length === 0 || (mode === 'selection' && selectedIds.size === 0)

  function handleStart() {
    if (selectionIncomplete) return
    setShowConfirm(true)
  }

  function handleConfirm() {
    mutation.mutate(buildFilter())
  }

  function openPlan(kind: 'once' | 'recurring') {
    if (selectionIncomplete) return
    // The plan keeps the filter of the moment it was opened.
    setPlan({ kind, params: buildFilter() ?? {} })
  }

  function closePlan() {
    setPlan(null)
  }

  function toggleId(id: string) {
    setSelectedIds(prev => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  function toggleAll(visible: Activity[]) {
    const allVisible = visible.every(a => selectedIds.has(a.id))
    if (allVisible) {
      setSelectedIds(prev => {
        const next = new Set(prev)
        for (const a of visible) next.delete(a.id)
        return next
      })
    } else {
      setSelectedIds(prev => {
        const next = new Set(prev)
        for (const a of visible) next.add(a.id)
        return next
      })
    }
  }

  const activities = activitiesData?.pages.flatMap(page => page.activities) ?? []
  const filteredActivities = activities
  const tagsReprocessed = selectedScopeKeys.includes('tags')
  const reprocessPreservationCopy = t('workshopOperations.reprocess.preservationCopy')

  const selectionSummary = (
    <>
      <p>
        {mode === 'selection'
          ? t('workshopOperations.reprocess.confirmSelection', { count: selectedIds.size })
          : t('workshopOperations.reprocess.confirmAll')}
      </p>
      <p>
        {t('workshopOperations.reprocess.scopeSummary')}:{' '}
        {selectedScopeKeys.length === 0
          ? t('workshopOperations.reprocess.noScopeSelected')
          : selectedScopeKeys.map(key => t(reprocessScopeLabelKey(key))).join(', ')}
      </p>
    </>
  )

  return (
    <div className="space-y-6">
      <div className="flex items-center gap-3">
        <Link
          to="/workshop"
          className="text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-200 transition-colors"
        >
          &#8592; {t('workshopOperations.workshop.title')}
        </Link>
        <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">
          {t('workshopOperations.reprocess.title')}
        </h1>
      </div>

      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5 space-y-4">
        <p className="text-sm text-neutral-500 dark:text-neutral-400">
          {t('workshopOperations.reprocess.description', { preservation: reprocessPreservationCopy })}
        </p>

        {/* Mode toggle */}
        <div className="flex gap-2">
          <button
            onClick={() => setMode('all')}
            className={`px-3 py-1.5 rounded-lg text-sm font-medium transition-colors cursor-pointer ${
              mode === 'all'
                ? 'bg-accent-DEFAULT text-white'
                : 'bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-200 dark:hover:bg-neutral-700'
            }`}
          >
            {t('workshopOperations.reprocess.modeAll')}
          </button>
          <button
            onClick={() => setMode('selection')}
            className={`px-3 py-1.5 rounded-lg text-sm font-medium transition-colors cursor-pointer ${
              mode === 'selection'
                ? 'bg-accent-DEFAULT text-white'
                : 'bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-200 dark:hover:bg-neutral-700'
            }`}
          >
            {t('workshopOperations.reprocess.modeSelection')}
          </button>
        </div>

        {/* Filter mode */}
        {mode === 'all' && (
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
            <div>
              <label htmlFor={`${idBase}-sport`} className="block text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                {t('workshopOperations.reprocess.filters.sport')}
              </label>
              <select
                id={`${idBase}-sport`}
                value={sportFilter}
                onChange={e => setSportFilter(e.target.value)}
                className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900
                           text-sm text-neutral-900 dark:text-neutral-100 px-2.5 py-1.5"
              >
                <option value="">{t('common.all')}</option>
                <option value="cycling">{t('workshopOperations.reprocess.sports.cycling')}</option>
                <option value="running">{t('workshopOperations.reprocess.sports.running')}</option>
                <option value="hiking">{t('workshopOperations.reprocess.sports.hiking')}</option>
                <option value="swimming">{t('workshopOperations.reprocess.sports.swimming')}</option>
                <option value="walking">{t('workshopOperations.reprocess.sports.walking')}</option>
                <option value="skiing">{t('workshopOperations.reprocess.sports.skiing')}</option>
                <option value="strength_training">{t('workshopOperations.reprocess.sports.strengthTraining')}</option>
              </select>
            </div>
            <div>
              <label
                htmlFor={`${idBase}-fileFormat`}
                className="block text-xs text-neutral-500 dark:text-neutral-400 mb-1"
              >
                {t('workshopOperations.reprocess.filters.fileFormat')}
              </label>
              <select
                id={`${idBase}-fileFormat`}
                value={formatFilter}
                onChange={e => setFormatFilter(e.target.value)}
                className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900
                           text-sm text-neutral-900 dark:text-neutral-100 px-2.5 py-1.5"
              >
                <option value="">{t('common.all')}</option>
                <option value="fit">FIT</option>
                <option value="gpx">GPX</option>
                <option value="tcx">TCX</option>
              </select>
            </div>
            <div>
              <label htmlFor={`${idBase}-after`} className="block text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                {t('workshopOperations.reprocess.filters.after')}
              </label>
              <input
                type="date"
                id={`${idBase}-after`}
                value={afterFilter}
                onChange={e => setAfterFilter(e.target.value)}
                className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900
                           text-sm text-neutral-900 dark:text-neutral-100 px-2.5 py-1.5"
              />
            </div>
            <div>
              <label htmlFor={`${idBase}-before`} className="block text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                {t('workshopOperations.reprocess.filters.before')}
              </label>
              <input
                type="date"
                id={`${idBase}-before`}
                value={beforeFilter}
                onChange={e => setBeforeFilter(e.target.value)}
                className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900
                           text-sm text-neutral-900 dark:text-neutral-100 px-2.5 py-1.5"
              />
            </div>
          </div>
        )}

        {/* Selection mode */}
        {mode === 'selection' && (
          <div className="space-y-2">
            <div className="relative">
              <svg
                xmlns="http://www.w3.org/2000/svg"
                viewBox="0 0 20 20"
                fill="currentColor"
                className="absolute left-2.5 top-1/2 -translate-y-1/2 w-4 h-4 text-neutral-400 pointer-events-none"
              >
                <path
                  fillRule="evenodd"
                  d="M9 3.5a5.5 5.5 0 100 11 5.5 5.5 0 000-11zM2 9a7 7 0 1112.452 4.391l3.328 3.329a.75.75 0 11-1.06 1.06l-3.329-3.328A7 7 0 012 9z"
                  clipRule="evenodd"
                />
              </svg>
              <input
                type="text"
                value={search}
                onChange={e => setSearch(e.target.value)}
                placeholder={t('workshopOperations.reprocess.searchPlaceholder')}
                className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900
                           text-sm text-neutral-900 dark:text-neutral-100 pl-8 pr-3 py-1.5
                           placeholder:text-neutral-400 dark:placeholder:text-neutral-500"
              />
            </div>

            <div className="max-h-64 overflow-y-auto rounded-lg border border-neutral-200 dark:border-neutral-700">
              {activitiesLoading ? (
                <div className="p-4 text-center text-sm text-neutral-400">
                  {t('workshopOperations.reprocess.loadingActivities')}
                </div>
              ) : filteredActivities.length === 0 ? (
                <div className="p-4 text-center text-sm text-neutral-400">
                  {activities.length === 0
                    ? t('workshopOperations.reprocess.noActivities')
                    : t('workshopOperations.reprocess.noMatches')}
                </div>
              ) : (
                <table className="w-full text-sm">
                  <thead>
                    <tr className="border-b border-neutral-200 dark:border-neutral-700 bg-neutral-50 dark:bg-neutral-800/50">
                      <th className="px-3 py-2 text-left">
                        <input
                          type="checkbox"
                          checked={
                            filteredActivities.length > 0 && filteredActivities.every(a => selectedIds.has(a.id))
                          }
                          onChange={() => toggleAll(filteredActivities)}
                          className="rounded accent-accent-DEFAULT"
                        />
                      </th>
                      <th className="px-3 py-2 text-left text-xs font-medium text-neutral-500 dark:text-neutral-400">
                        {t('workshopOperations.reprocess.table.date')}
                      </th>
                      <th className="px-3 py-2 text-left text-xs font-medium text-neutral-500 dark:text-neutral-400">
                        {t('workshopOperations.reprocess.table.sport')}
                      </th>
                      <th className="px-3 py-2 text-left text-xs font-medium text-neutral-500 dark:text-neutral-400">
                        {t('workshopOperations.reprocess.table.title')}
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {filteredActivities.map((a, i) => (
                      <tr
                        key={a.id}
                        className={`border-b border-neutral-100 dark:border-neutral-800 cursor-pointer
                          hover:bg-neutral-50 dark:hover:bg-neutral-800/50
                          ${i % 2 === 0 ? '' : 'bg-neutral-50/50 dark:bg-neutral-800/20'}`}
                        onClick={() => toggleId(a.id)}
                      >
                        <td className="px-3 py-1.5" onClick={e => e.stopPropagation()}>
                          <input
                            type="checkbox"
                            checked={selectedIds.has(a.id)}
                            onChange={() => toggleId(a.id)}
                            className="rounded accent-accent-DEFAULT"
                          />
                        </td>
                        <td className="px-3 py-1.5 text-neutral-600 dark:text-neutral-300 whitespace-nowrap">
                          {fmtDateCompact(a.started_at, a.timezone)}
                        </td>
                        <td className="px-3 py-1.5 text-neutral-600 dark:text-neutral-300">
                          {sportLabel(a.sport_type, a.sub_type, { language })}
                        </td>
                        <td className="px-3 py-1.5 text-neutral-900 dark:text-neutral-100 truncate max-w-[200px]">
                          {displayActivityTitle(a, t('workshopOperations.reprocess.untitled')) ===
                          t('workshopOperations.reprocess.untitled') ? (
                            <span className="text-neutral-400 italic">
                              {t('workshopOperations.reprocess.untitled')}
                            </span>
                          ) : (
                            displayActivityTitle(a, t('workshopOperations.reprocess.untitled'))
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
              {selectedIds.size > 0 && (
                <div className="px-3 py-2 text-xs text-neutral-500 dark:text-neutral-400 border-t border-neutral-200 dark:border-neutral-700">
                  {t('workshopOperations.reprocess.selectedCount', { count: selectedIds.size })}
                </div>
              )}
              {hasNextPage && (
                <div className="px-3 py-2 border-t border-neutral-200 dark:border-neutral-700">
                  <button
                    onClick={() => fetchNextPage()}
                    disabled={isFetchingNextPage}
                    className="text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 disabled:opacity-50 cursor-pointer"
                  >
                    {isFetchingNextPage ? t('common.loading') : t('workshopOperations.reprocess.loadMore')}
                  </button>
                </div>
              )}
            </div>
          </div>
        )}

        {/* Scope selection */}
        <div>
          <label className="block text-xs text-neutral-500 dark:text-neutral-400 mb-2">
            {t('workshopOperations.reprocess.scopeLabel')}
          </label>
          <ScopeCheckboxList
            selected={scope}
            onToggle={toggleScope}
            layout="inline"
            capabilities={capabilities}
            workshopScopes={WORKSHOP_SCOPE_KEYS}
            disabledKeys={disabledScopeKeys}
            workshopScopeFooter={key =>
              key === VALUE_CHECK_SCOPE ? (
                <Link to="/activities?value_review=open" className={linkButtonXs}>
                  {openValueReviews
                    ? t('valueCheck.workshop.showOpenCount', { count: openValueReviews })
                    : t('valueCheck.workshop.showOpen')}
                </Link>
              ) : null
            }
          />
          {valueCheckMode && (
            <p className="mt-2 text-xs text-neutral-500 dark:text-neutral-400">
              {t('valueCheck.workshop.exclusiveNote')}
            </p>
          )}
        </div>

        {/* Action */}
        <div className="space-y-3">
          <div className="flex flex-wrap items-center gap-2">
            {/* The value re-check runs alone and is not planned: its start opens the preview. */}
            {valueCheckMode ? (
              <button
                ref={previewButtonRef}
                type="button"
                onClick={startValueCheckPreview}
                disabled={valueCheckStartDisabled}
                className="px-4 py-2 rounded-lg text-sm font-medium bg-accent-DEFAULT text-white
                           hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed
                           transition-colors cursor-pointer"
              >
                {t('valueCheck.workshop.previewButton')}
              </button>
            ) : (
              <>
                <button
                  type="button"
                  onClick={handleStart}
                  disabled={mutation.isPending || recomputeActive || selectionIncomplete}
                  className="inline-flex items-center gap-2 px-4 py-2 rounded-lg text-sm font-medium bg-accent-DEFAULT text-white
                             hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed
                             transition-colors cursor-pointer"
                >
                  {mutation.isPending && <Spinner className="h-3.5 w-3.5" />}
                  {mutation.isPending
                    ? t('workshopOperations.reprocess.processing')
                    : t('workshopOperations.reprocess.startButton')}
                </button>
                <button
                  type="button"
                  onClick={() => openPlan('once')}
                  disabled={selectionIncomplete}
                  className={secondaryButtonClass}
                >
                  {t('workshopOperations.reprocess.planOnce')}
                </button>
                <button
                  type="button"
                  onClick={() => openPlan('recurring')}
                  disabled={selectionIncomplete}
                  className={secondaryButtonClass}
                >
                  {t('workshopOperations.reprocess.planRecurring')}
                </button>
              </>
            )}
          </div>

          {showStatus && recomputeStatus && (
            <RecomputeStatusNote
              status={recomputeStatus}
              onWithdraw={
                canWithdraw && recomputeStatus.status === 'waiting'
                  ? () => withdraw.mutate(recomputeStatus.schedule_id)
                  : undefined
              }
              withdrawing={withdraw.isPending}
            />
          )}
          {showStatusError && <RecomputeStatusError onRetry={() => void statusQuery.refetch()} />}
        </div>
        {valueCheckMode && tooManySelected && (
          <p className="text-sm text-neutral-600 dark:text-neutral-400">
            {t('valueCheck.workshop.tooMany', { max: MAX_VALUE_RUN_ACTIVITY_IDS })}
          </p>
        )}

        {/* A re-check running or previewed while its dialog is closed. */}
        {!runDialogOpen && (run.phase === 'checking' || run.phase === 'applying' || run.phase === 'preview') && (
          <div role="status" className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
            <span className="flex items-center gap-2 text-neutral-600 dark:text-neutral-400">
              {run.phase !== 'preview' && <Spinner className="h-4 w-4 text-accent-DEFAULT" />}
              {run.phase === 'preview'
                ? t('valueCheck.workshop.previewSummary', { count: run.counts?.processed ?? 0 })
                : t(
                    run.phase === 'checking'
                      ? 'valueCheck.workshop.attachedPreview'
                      : 'valueCheck.workshop.attachedRunning',
                    {
                      current: run.progress?.current ?? 0,
                      total: run.progress?.total ?? 0,
                    },
                  )}
            </span>
            <button
              ref={reopenButtonRef}
              type="button"
              onClick={() => setRunDialogOpen(true)}
              className="cursor-pointer text-accent-DEFAULT hover:underline"
            >
              {t('valueCheck.workshop.attachedOpen')}
            </button>
          </div>
        )}

        {runDialogOpen && (
          <ValueCheckRunDialog
            run={run}
            autoCorrectionOff={enrichmentSettings?.enable_value_auto_correction === false}
            onStartPreview={() => void run.start()}
            onClose={closeRunDialog}
          />
        )}

        {/* Confirmation dialog */}
        {showConfirm && (
          <ModalShell
            onClose={() => setShowConfirm(false)}
            maxWidth="max-w-sm"
            className="w-full mx-4 space-y-4"
            ariaLabelledBy="reprocess-confirm-title"
          >
            <h3 id="reprocess-confirm-title" className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
              {t('workshopOperations.reprocess.confirmTitle')}
            </h3>
            <div className="space-y-4 text-sm text-neutral-500 dark:text-neutral-400">{selectionSummary}</div>
            <p className="text-sm text-neutral-500 dark:text-neutral-400">
              {tagsReprocessed ? reprocessPreservationCopy : t('workshopOperations.reprocess.preservationWithoutTags')}
            </p>
            <div className="flex justify-end gap-3">
              <button
                type="button"
                onClick={() => setShowConfirm(false)}
                className="px-4 py-2 rounded-lg text-sm text-neutral-600 dark:text-neutral-400
                           hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
              >
                {t('common.cancel')}
              </button>
              <button
                type="button"
                onClick={handleConfirm}
                disabled={mutation.isPending}
                className="px-4 py-2 rounded-lg text-sm font-medium bg-accent-DEFAULT text-white
                           hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
              >
                {t('common.confirm')}
              </button>
            </div>
          </ModalShell>
        )}

        {plan?.kind === 'once' && (
          <PlanRecomputeDialog
            params={plan.params}
            summary={<div className="space-y-1">{selectionSummary}</div>}
            onClose={closePlan}
          />
        )}

        {plan?.kind === 'recurring' && (
          <TaskScheduleEditor
            client="user"
            draft={{ task_key: RECOMPUTE_TASK_KEY, params: plan.params }}
            task={recomputeTask}
            frequencies={RECURRING_FREQUENCIES}
            defaultZone={browserTimeZone()}
            title={t('workshopOperations.reprocess.planRecurringTitle')}
            description={frequency => (
              <div className="space-y-1">
                <p>
                  {frequency === 'manual'
                    ? t('workshopOperations.reprocess.planDialog.manualDescription')
                    : t('workshopOperations.reprocess.planDialog.recurringDescription')}
                </p>
                {selectionSummary}
              </div>
            )}
            savedMessage={t('workshopOperations.reprocess.planned.recurringMessage', {
              page: t('workshopTasks.title'),
            })}
            onClose={closePlan}
            onSaved={() => {
              void queryClient.invalidateQueries({ queryKey: USER_TASK_SCHEDULES_QUERY_KEY })
              closePlan()
            }}
          />
        )}
      </div>
    </div>
  )
}

/** The state of the followed recompute could not be read. */
function RecomputeStatusError({ onRetry }: { onRetry: () => void }) {
  const { t } = useTranslation()
  return (
    <div
      role="alert"
      className="flex flex-wrap items-center gap-2 rounded-lg border px-3 py-2 text-sm bg-red-50 dark:bg-red-950/30 border-red-200 dark:border-red-800 text-red-800 dark:text-red-200"
    >
      <span>{t('workshopOperations.reprocess.status.loadError')}</span>
      <button type="button" onClick={onRetry} className="font-medium underline cursor-pointer">
        {t('common.retry')}
      </button>
    </div>
  )
}

/** Run code with which the scheduler ends a run that was stopped on request. */
const CANCELLED_CODE = 'cancelled'

/** State text and hint of a recompute that waits, by what it waits for. */
function waitingTexts(status: RecomputeWaitingStatus, t: TFunction): { state: string; detail: string } {
  if (status.wait_reason === 'queued') {
    return {
      state: t('workshopOperations.reprocess.waitingQueued'),
      detail: t('workshopOperations.reprocess.status.waitingHint'),
    }
  }
  if (status.wait_reason === 'retry') {
    const due = formatDueTime(status.due_at)
    return {
      state: due
        ? t(
            due.sameDay ? 'workshopOperations.reprocess.waitingRetryAt' : 'workshopOperations.reprocess.waitingRetryOn',
            {
              time: due.time,
            },
          )
        : t('workshopOperations.reprocess.waitingForStart'),
      detail: t('workshopOperations.reprocess.status.waitingRetryHint'),
    }
  }
  return {
    state: t('workshopOperations.reprocess.waitingForStart'),
    detail: t('workshopOperations.reprocess.status.waitingHint'),
  }
}

/**
 * State of the followed recompute: waiting for a worker or a retry, its
 * progress, or its outcome. A stopped run reads as cancelled and a skipped
 * one gives its reason; neither is shown as a failure. A waiting start
 * offers to be withdrawn when `onWithdraw` is given.
 */
function RecomputeStatusNote({
  status,
  onWithdraw,
  withdrawing = false,
}: {
  status: RecomputeStatus
  onWithdraw?: () => void
  withdrawing?: boolean
}) {
  const { t } = useTranslation()
  if (status.status === 'idle') return null

  let state: string
  let partial: string | null = null
  let leftOut: string | null = null
  let detail: string | null = null
  let tone: 'neutral' | 'failed' = 'neutral'
  if (status.status === 'waiting') {
    ;({ state, detail } = waitingTexts(status, t))
  } else {
    const params = { processed: status.processed, failed: status.errors, total: status.total }
    const message = getRunMessage({ message_code: status.message_code ?? null, params })?.text ?? null
    if (status.status === 'running') {
      state =
        status.total > 0
          ? t('workshopOperations.reprocess.status.running', params)
          : t('workshopOperations.reprocess.status.runningPreparing')
      if (status.errors > 0) detail = t('workshopOperations.reprocess.errorCount', { count: status.errors })
    } else if (status.status === 'completed') {
      state = t('workshopOperations.reprocess.status.completed')
      detail = message ?? t('workshopOperations.reprocess.run.done', params)
    } else if (status.status === 'skipped') {
      state = t('workshopOperations.reprocess.status.skipped')
      detail = getSkipReasonText(status.message_code)
    } else if (status.message_code === CANCELLED_CODE) {
      state = t('workshopOperations.reprocess.status.cancelled')
    } else {
      state = t('workshopOperations.reprocess.status.failed')
      detail = message
      tone = 'failed'
    }
    leftOut = skippedScopesText(status.skipped_scopes)
    if (status.partial) {
      partial = t('workshopOperations.reprocess.status.partial', { count: status.partial })
      const stages = Object.keys(status.skipped_stages ?? {})
        .map(key => t(reprocessScopeLabelKey(key), { defaultValue: '' }))
        .filter(Boolean)
      if (stages.length > 0) {
        const list = formatList(stages)
        partial += ` ${t('workshopOperations.reprocess.status.skippedStages', { stages: list })}`
      }
    }
  }

  const busy = status.status === 'waiting' || status.status === 'running'
  const failed = tone === 'failed'
  return (
    <div
      role="status"
      aria-live="polite"
      className={`flex items-start gap-2 rounded-lg border px-3 py-2 text-sm ${
        failed
          ? 'bg-red-50 dark:bg-red-950/30 border-red-200 dark:border-red-800 text-red-800 dark:text-red-200'
          : 'bg-neutral-50 dark:bg-neutral-800/50 border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300'
      }`}
    >
      {busy && <Spinner className="h-4 w-4 shrink-0 mt-0.5" />}
      <div className="space-y-0.5">
        <p>
          <span className="font-medium">{t('workshopOperations.reprocess.status.title')}</span> <span>{state}</span>
        </p>
        {detail && <p className={failed ? undefined : 'text-neutral-500 dark:text-neutral-400'}>{detail}</p>}
        {partial && <p>{partial}</p>}
        {leftOut && <p>{leftOut}</p>}
        {onWithdraw && (
          <button
            type="button"
            onClick={onWithdraw}
            disabled={withdrawing}
            className="text-accent-DEFAULT hover:underline disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
          >
            {t('workshopOperations.reprocess.withdrawStart')}
          </button>
        )}
      </div>
    </div>
  )
}
