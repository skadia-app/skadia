import {
  type QueryClient,
  skipToken,
  useMutation,
  useMutationState,
  useQuery,
  useQueryClient,
} from '@tanstack/react-query'
import { useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ApiError } from '@/api/client'
import {
  type ActivityDetail,
  acknowledgeValueDecision,
  revertValueDecision,
  applyDeviceValueRules,
  cancelValueJob,
  conflictingValueJobId,
  deleteValueDecision,
  dismissValueTransition,
  fetchValueCheck,
  fetchValueCheckStatus,
  fetchValueJob,
  isTerminalJobStatus,
  isValueJobStarted,
  putValueDecision,
  VALUE_METRICS,
  type ValueCheck,
  type ValueCheckJobCounts,
  type ValueCheckJobSelection,
  type ValueJob,
  type ValueJobAccepted,
  type ValueJobStarted,
  type ValueMetricName,
  type ValueSource,
  valueErrorCode,
} from '@/api/valueCheck'
import { useToast } from '@/lib/toast'
import { valueCheckFingerprint } from '@/lib/valueCheckFingerprint'
import {
  invalidateAfterDerivedRecompute,
  invalidateAfterSplit,
  invalidateAfterValueDecision,
  invalidateAfterValueRun,
  invalidateValueCheck,
  type ValueInvalidationContext,
} from '@/lib/valueCheckInvalidation'
import { demReasonKey, metricKey, transitionFailureKey } from '@/lib/valueCheckLabels'
import { valueCheckQueryKey, valueCheckStatusQueryKey, valueJobQueryKey } from '@/lib/valueCheckQueryKeys'

// Status polling (light status read): fast at first, slower after a minute,
// never in a background tab, and not longer than 15 minutes per pending state.
export const STATUS_FAST_INTERVAL_MS = 3_000
export const STATUS_SLOW_INTERVAL_MS = 10_000
export const STATUS_FAST_PHASE_MS = 60_000
export const STATUS_POLL_LIMIT_MS = 15 * 60_000
/** After a 202 the transition may not be visible yet: poll this long regardless. */
export const EXPECT_CHANGE_WINDOW_MS = 15_000
export const VALUE_JOB_INTERVAL_MS = 2_000
/** Result toasts of value jobs carry counts: they stay longer than the default. */
export const VALUE_RESULT_TOAST_MS = 8_000
/**
 * How long the value check carried by a detail response counts as current:
 * the detail and the value-check read compute the same thing, so a page load
 * reads it once.
 */
export const DETAIL_SEED_FRESH_MS = 10_000

// Client-only state kept in the query cache (never fetched): shared by every
// component of the page, per QueryClient, and wiped with the cache on logout.
const expectQueryKey = (id: string | undefined) => ['activity-value-check-expect', id] as const
const pollQueryKey = (id: string | undefined) => ['activity-value-check-poll', id] as const

interface PollState {
  /** Polling gave up after the time limit; the source selection offers a refresh. */
  stopped: boolean
  /** Time of the last manual refresh; restarts the time limit. */
  restartedAt: number
}

function useLocalCacheState<T>(key: readonly unknown[]): T | undefined {
  const { data } = useQuery<T>({ queryKey: key, queryFn: skipToken, staleTime: Number.POSITIVE_INFINITY })
  return data
}

/**
 * A request answered 202: the transition runs in the background and may not
 * be visible in the next read yet. Polls the status for a short while even
 * without a pending state. Called by the decision mutations and the split flow.
 */
export function expectChange(qc: QueryClient, id: string): void {
  qc.setQueryData(expectQueryKey(id), Date.now() + EXPECT_CHANGE_WINDOW_MS)
}

/** Restarts status polling after it stopped and re-reads the value check. */
export function refreshValueCheckStatus(qc: QueryClient, id: string): void {
  qc.setQueryData<PollState>(pollQueryKey(id), { stopped: false, restartedAt: Date.now() })
  invalidateValueCheck(qc, id)
}

/** Whether the page polls the status of a queued recompute, so that its end is noticed without reading the detail. */
export function isRecomputePolled(qc: QueryClient, id: string | undefined): boolean {
  const pending = qc.getQueryData<ValueCheck | null>(valueCheckQueryKey(id))?.recompute_pending ?? false
  return pending && !qc.getQueryData<PollState>(pollQueryKey(id))?.stopped
}

/** Key of the state polling waits for, or null when nothing is pending. */
function pendingStateKey(id: string, vc: ValueCheck): string | null {
  for (const m of VALUE_METRICS) {
    const tr = vc[m].transition
    if (tr?.state === 'pending') return `${id}:${tr.requested_at}`
  }
  return vc.recompute_pending ? `${id}:recompute` : null
}

function seedFromDetail(qc: QueryClient, id: string | undefined): { data: ValueCheck | null; at: number } | undefined {
  if (!id) return undefined
  const data = qc.getQueryData<ActivityDetail>(['activity', id])
  // Only a detail response carries the key; edit responses do not.
  if (!data || typeof data !== 'object' || !('value_check' in data)) return undefined
  return { data: data.value_check ?? null, at: qc.getQueryState(['activity', id])?.dataUpdatedAt ?? 0 }
}

/** Resolves when the detail query of `id` is not fetching (at once when it is not). */
function detailFetchSettled(qc: QueryClient, id: string): Promise<void> | null {
  const cache = qc.getQueryCache()
  const detail = cache.find({ queryKey: ['activity', id], exact: true })
  if (detail?.state.fetchStatus !== 'fetching') return null
  return new Promise(resolve => {
    const unsubscribe = cache.subscribe(event => {
      if (event.query === detail && detail.state.fetchStatus !== 'fetching') {
        unsubscribe()
        resolve()
      }
    })
  })
}

/**
 * Reads the value check, or takes it from the detail when a detail fetch is
 * running and this query was never read itself (a first load: the detail
 * computes the same value check). Waiting is safe for an invalidation too: the
 * detail that lands after the wait is at least as new as a read now. A detail
 * that failed or carries no value check falls back to the read.
 */
async function readValueCheck(qc: QueryClient, id: string): Promise<ValueCheck | null> {
  const neverRead = (qc.getQueryState(valueCheckQueryKey(id))?.dataUpdateCount ?? 0) === 0
  const settled = neverRead ? detailFetchSettled(qc, id) : null
  if (settled) {
    const waitedFrom = Date.now()
    await settled
    const seed = seedFromDetail(qc, id)
    if (seed && seed.at >= waitedFrom) return seed.data
  }
  return fetchValueCheck(id)
}

// Older, partial responses must not reach polling, notices or the correction form.
function usableCheck(check: ValueCheck | null | undefined) {
  if (!check) return check
  if (!Array.isArray(check.derived_fields) || !VALUE_METRICS.every(metric => Array.isArray(check[metric]?.candidates)))
    return null
  return check
}

/**
 * The value check of one activity (`null` for a multisport parent,
 * `undefined` while not loaded yet). Seeded from a cached detail that carries
 * the value check; a seed younger than `DETAIL_SEED_FRESH_MS` is not read
 * again on mount, every other mount refetches. A first load waits for a
 * detail fetch that is running and takes its value check (one computation per
 * page load). While a transition or the derived recompute is pending, or
 * shortly after a 202, the light status read is polled and the full read
 * refetched once per change.
 *
 * Call once per page and pass the result down: each call runs its own polling
 * bookkeeping.
 */
export function useActivityValueCheck(id: string | undefined): ValueCheck | null | undefined {
  const qc = useQueryClient()
  const full = useQuery({
    queryKey: valueCheckQueryKey(id),
    queryFn: () => readValueCheck(qc, id as string),
    enabled: !!id,
    // A seed (never read here) stays current briefly; read data is stale at
    // once, so a later mount refetches. Invalidations fetch regardless.
    staleTime: query => (query.state.dataUpdateCount === 0 ? DETAIL_SEED_FRESH_MS : 0),
    initialData: () => seedFromDetail(qc, id)?.data,
    initialDataUpdatedAt: () => seedFromDetail(qc, id)?.at,
  })
  const valueCheck = usableCheck(full.data)

  const expectUntil = useLocalCacheState<number>(expectQueryKey(id))
  const poll = useLocalCacheState<PollState>(pollQueryKey(id))
  const restartedAt = poll?.restartedAt ?? 0

  // First time the current pending state was seen, per `${id}:<state>`.
  const firstSeen = useRef(new Map<string, number>())
  const [, setTick] = useState(0)

  const now = Date.now()
  const pendingKey = id && valueCheck ? pendingStateKey(id, valueCheck) : null
  let pendingSince = 0
  if (pendingKey) {
    const seen = firstSeen.current.get(pendingKey)
    pendingSince = Math.max(seen ?? now, restartedAt)
    if (seen !== pendingSince) firstSeen.current.set(pendingKey, pendingSince)
  }
  const expecting = expectUntil !== undefined && now < expectUntil
  const pendingExpired = !!pendingKey && now - pendingSince >= STATUS_POLL_LIMIT_MS
  const polling = !!id && ((!!pendingKey && !pendingExpired) || expecting)
  const stopped = pendingExpired && !expecting

  const timing = useRef({ pendingKey, pendingSince })
  timing.current = { pendingKey, pendingSince }

  const status = useQuery({
    queryKey: valueCheckStatusQueryKey(id),
    queryFn: () => fetchValueCheckStatus(id as string),
    enabled: polling,
    staleTime: 0,
    refetchIntervalInBackground: false,
    refetchInterval: () => {
      const { pendingKey: key, pendingSince: since } = timing.current
      if (!key) return STATUS_FAST_INTERVAL_MS // only the window after a 202
      const elapsed = Date.now() - since
      if (elapsed >= STATUS_POLL_LIMIT_MS) return false
      return elapsed < STATUS_FAST_PHASE_MS ? STATUS_FAST_INTERVAL_MS : STATUS_SLOW_INTERVAL_MS
    },
  })

  // Re-render at the next boundary: end of the 202 window or the time limit.
  useEffect(() => {
    const deadlines: number[] = []
    if (expecting && expectUntil !== undefined) deadlines.push(expectUntil)
    if (pendingKey && !pendingExpired) deadlines.push(pendingSince + STATUS_POLL_LIMIT_MS)
    if (deadlines.length === 0) return
    const wait = Math.max(0, Math.min(...deadlines) - Date.now())
    const timer = setTimeout(() => setTick(n => n + 1), wait)
    return () => clearTimeout(timer)
  }, [expecting, expectUntil, pendingKey, pendingExpired, pendingSince])

  // Publish the stopped state for the source selection (useValueCheckPolling).
  useEffect(() => {
    if (!id) return
    if ((poll?.stopped ?? false) === stopped) return
    qc.setQueryData<PollState>(pollQueryKey(id), { stopped, restartedAt })
  }, [qc, id, stopped, poll?.stopped, restartedAt])

  // One full read per change: compare only a status newer than the full read,
  // and request each status fingerprint once.
  const requested = useRef<string | null>(null)
  const statusData = status.data
  const statusAt = status.dataUpdatedAt
  const fullAt = full.dataUpdatedAt
  useEffect(() => {
    if (!id || !statusData || !valueCheck || statusAt <= fullAt) return
    const statusPrint = valueCheckFingerprint(statusData, valueCheck)
    if (statusPrint === valueCheckFingerprint(valueCheck)) {
      requested.current = null
      return
    }
    if (requested.current === statusPrint) return
    requested.current = statusPrint
    qc.invalidateQueries({ queryKey: valueCheckQueryKey(id) })
  }, [qc, id, statusData, statusAt, valueCheck, fullAt])

  return valueCheck
}

/** Polling state for the source selection: `stopped` after the time limit, and the refresh action. */
export function useValueCheckPolling(id: string | undefined): { stopped: boolean; refreshStatus: () => void } {
  const qc = useQueryClient()
  const poll = useLocalCacheState<PollState>(pollQueryKey(id))
  const refreshStatus = useCallback(() => {
    if (id) refreshValueCheckStatus(qc, id)
  }, [qc, id])
  return { stopped: poll?.stopped ?? false, refreshStatus }
}

/**
 * Applies the invalidation sets when the value check settles: a transition
 * finished or failed, a split completed, the derived recompute finished, or a
 * metric's version changed elsewhere (another tab or user action).
 *
 * The previous snapshot is kept per activity id: switching activities
 * produces no edge. The first snapshot may come from the cache and the
 * refetch on mount then produces the edge for a change that finished while
 * the page was closed.
 *
 * `options.splitsFollowed`: the caller follows a split in one step itself
 * (the editor's split flow reports its outcome and invalidates both parts),
 * so split transitions are left out here: one toast and one invalidation.
 */
export function useValueCheckSettle(
  id: string | undefined,
  valueCheck: ValueCheck | null | undefined,
  ctx: ValueInvalidationContext = {},
  options: { splitsFollowed?: boolean } = {},
): void {
  const qc = useQueryClient()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const prev = useRef<{ id: string | undefined; snapshot: ValueCheck | null | undefined }>({
    id: undefined,
    snapshot: undefined,
  })
  const ctxRef = useRef(ctx)
  ctxRef.current = ctx
  const splitsFollowed = options.splitsFollowed ?? false

  useEffect(() => {
    if (prev.current.id !== id) {
      prev.current = { id, snapshot: valueCheck }
      return
    }
    if (valueCheck === undefined) return
    const before = prev.current.snapshot
    prev.current = { id, snapshot: valueCheck }
    if (!id || !before || !valueCheck || before === valueCheck) return

    const context = ctxRef.current
    let decisionSettled = false
    for (const m of VALUE_METRICS) {
      const was = before[m]
      const is = valueCheck[m]
      const wasT = was.transition
      const isT = is.transition
      if (splitsFollowed && (wasT?.split || isT?.split)) continue

      if (wasT && !isT) decisionSettled = true
      if (wasT?.state === 'pending' && isT?.state === 'failed') {
        decisionSettled = true
        addToast({
          type: 'error',
          title: t('valueCheck.notice.title.failed', { metric: t(metricKey(m)) }),
          message: t(transitionFailureKey(isT.failed_code)),
          duration: 0,
        })
      }
      if (!wasT && !isT && was.version !== is.version) decisionSettled = true

      // The split ran when `done` turned true, or when the split transition
      // vanished before `done` was seen.
      const split = wasT?.split ?? isT?.split
      const wasDone = wasT?.split?.done ?? false
      const isDone = isT ? (isT.split?.done ?? false) : !!wasT?.split
      if (split && !wasDone && isDone) {
        invalidateAfterSplit(qc, id, split.new_activity_id, context)
      }
    }
    if (decisionSettled) invalidateAfterValueDecision(qc, id, context)
    if (before.recompute_pending && !valueCheck.recompute_pending) invalidateAfterDerivedRecompute(qc, id)
  }, [qc, id, valueCheck, t, addToast, splitsFollowed])
}

export interface ValueDecisionCallOptions {
  /** Called with the new value check (200) or the started job (202). */
  onSuccess?: (result: ValueCheck | ValueJobStarted) => void
}

// The per-call callback travels with the request: TanStack runs the callbacks
// passed to `mutate` only for the latest call, but the hook-level ones for
// every call, so requests for different metrics in flight together each keep
// their own.
type DecisionRequest = (
  | { kind: 'put'; metric: ValueMetricName; body: { source: ValueSource; source_activity_id?: string } }
  | { kind: 'clear'; metric: ValueMetricName }
  | { kind: 'acknowledge'; metric: ValueMetricName }
  | { kind: 'revert'; metric: ValueMetricName }
  | { kind: 'dismiss'; metric: ValueMetricName }
) &
  ValueDecisionCallOptions

// 409 answers that only mean "read again": an info toast, no error.
const CONFLICT_TOAST_KEYS: ReadonlyMap<string, string> = new Map([
  ['value_decision_version_conflict', 'valueCheck.errors.versionConflict'],
  ['split_in_progress', 'valueCheck.errors.splitInProgress'],
  ['value_transition_pending', 'valueCheck.errors.transitionPending'],
])

const decisionMutationKey = (id: string) => ['activity-value-decision', id] as const

/**
 * Decision calls of one activity, each with the metric's current version as
 * `If-Match`. Requests for different metrics may be in flight together; each
 * is tracked on its own.
 */
export function useValueDecision(
  id: string,
  valueCheck: ValueCheck | null | undefined,
  ctx: ValueInvalidationContext = {},
) {
  const qc = useQueryClient()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const latest = useRef(valueCheck)
  latest.current = valueCheck
  const ctxRef = useRef(ctx)
  ctxRef.current = ctx

  const mutation = useMutation({
    mutationKey: decisionMutationKey(id),
    mutationFn: (req: DecisionRequest): Promise<ValueCheck | ValueJobStarted> => {
      const vc = latest.current
      if (!vc) return Promise.reject(new Error('value check not loaded'))
      const version = vc[req.metric].version
      switch (req.kind) {
        case 'put':
          return putValueDecision(id, req.metric, req.body, version)
        case 'clear':
          return deleteValueDecision(id, req.metric, version)
        case 'acknowledge':
          return acknowledgeValueDecision(id, req.metric, version)
        case 'revert':
          return revertValueDecision(id, req.metric, version)
        case 'dismiss':
          return dismissValueTransition(id, req.metric, version)
      }
    },
    onSuccess: (result, req) => {
      if (isValueJobStarted(result)) {
        expectChange(qc, id)
        invalidateValueCheck(qc, id)
        addToast({ type: 'info', title: t('valueCheck.notice.started', { metric: t(metricKey(req.metric)) }) })
      } else {
        qc.setQueryData(valueCheckQueryKey(id), result)
        invalidateAfterValueDecision(qc, id, ctxRef.current)
      }
      // A taken-back automatic correction leaves its finding open; say so
      // only when the returned state shows the open hint.
      if (req.kind === 'revert' && !isValueJobStarted(result) && result[req.metric].review_state === 'open') {
        addToast({ type: 'info', title: t('valueCheck.notice.revertOpenNote', { count: 1 }) })
      }
      req.onSuccess?.(result)
    },
    onError: err => {
      const status = err instanceof ApiError ? err.status : 0
      const code = valueErrorCode(err)
      const conflictKey = status === 409 && code ? CONFLICT_TOAST_KEYS.get(code) : undefined
      if (conflictKey) {
        invalidateValueCheck(qc, id)
        addToast({ type: 'info', title: t(conflictKey) })
        return
      }
      if (status === 422 && code === 'dem_unavailable') {
        const json = (err as ApiError).json ?? {}
        const reason = typeof json.reason === 'string' ? json.reason : null
        const pct = typeof json.coverage_pct === 'number' ? Math.round(json.coverage_pct) : undefined
        addToast({
          type: 'error',
          title: t('valueCheck.errors.demUnavailable'),
          message: t(demReasonKey(reason), { pct }),
          duration: 0,
        })
        return
      }
      const titleKey =
        status === 422
          ? ({
              no_original_file: 'valueCheck.errors.noOriginalFile',
              value_source_unavailable: 'valueCheck.errors.sourceUnavailable',
              value_check_not_applicable: 'valueCheck.errors.notApplicable',
            }[code ?? ''] ?? 'valueCheck.errors.generic')
          : 'valueCheck.errors.generic'
      if (status === 409) invalidateValueCheck(qc, id)
      addToast({ type: 'error', title: t(titleKey), duration: 0 })
    },
  })

  const { mutate } = mutation
  const put = useCallback(
    (
      metric: ValueMetricName,
      body: { source: ValueSource; source_activity_id?: string },
      options?: ValueDecisionCallOptions,
    ) => mutate({ kind: 'put', metric, body, onSuccess: options?.onSuccess }),
    [mutate],
  )
  const clear = useCallback(
    (metric: ValueMetricName, options?: ValueDecisionCallOptions) =>
      mutate({ kind: 'clear', metric, onSuccess: options?.onSuccess }),
    [mutate],
  )
  const acknowledge = useCallback(
    (metric: ValueMetricName, options?: ValueDecisionCallOptions) =>
      mutate({ kind: 'acknowledge', metric, onSuccess: options?.onSuccess }),
    [mutate],
  )
  /** Takes back the automatic correction; the finding stays open. */
  const revert = useCallback(
    (metric: ValueMetricName, options?: ValueDecisionCallOptions) =>
      mutate({ kind: 'revert', metric, onSuccess: options?.onSuccess }),
    [mutate],
  )

  const dismiss = useCallback(
    (metric: ValueMetricName, options?: ValueDecisionCallOptions) =>
      mutate({ kind: 'dismiss', metric, onSuccess: options?.onSuccess }),
    [mutate],
  )

  const pendingMetrics = usePendingValueMetrics(id)

  return {
    put,
    clear,
    acknowledge,
    revert,
    /** Removes the metric's failed change; the decision stays. */
    dismiss,
    /** Metrics with a request in flight. */
    pendingMetrics,
  }
}

export function usePendingValueMetrics(id: string): ReadonlySet<ValueMetricName> {
  // Every request of this activity still in flight, not only the latest one.
  const pending = useMutationState({
    filters: { mutationKey: decisionMutationKey(id), status: 'pending' },
    select: m => (m.state.variables as DecisionRequest | undefined)?.metric,
  })
  const pendingMetrics = new Set<ValueMetricName>()
  for (const m of pending) if (m) pendingMetrics.add(m)

  return pendingMetrics
}

/**
 * Status of a value job (`value_check`, `value_bulk`) while it runs; polling
 * stops at a terminal status or on unmount. Progress outside the page is the
 * active-jobs indicator.
 */
export function useValueJob(jobId: string | null | undefined) {
  return useQuery({
    queryKey: valueJobQueryKey(jobId),
    queryFn: () => fetchValueJob(jobId as string),
    enabled: !!jobId,
    staleTime: 0,
    refetchInterval: query => {
      const data = query.state.data as ValueJob | undefined
      return data && isTerminalJobStatus(data.status) ? false : VALUE_JOB_INTERVAL_MS
    },
  })
}

export type ValueCheckRunPhase =
  'idle' | 'checking' | 'preview' | 'none' | 'applying' | 'done' | 'busy' | 'failed' | 'cancelled'

/** What a value re-check flow asks its start route for. */
export interface ValueCheckRunStart {
  dryRun: boolean
  /** The completed dry run whose selection the real run takes (Workshop confirm). */
  fromJob?: string
}

export interface ValueCheckRunOptions {
  /** `confirm()` starts the real run from the completed preview (`fromJob`) instead of a plain real run. */
  confirmFromPreview?: boolean
}

/** Outcome of `cancel()`: requested (or done), the job had already ended, or the request failed. */
export type ValueCheckCancelResult = 'requested' | 'notRunning' | 'failed'

interface ValueCheckRunState {
  phase: ValueCheckRunPhase
  /** Counts of the finished dry run (`preview`) or real run (`done`, `cancelled`). */
  counts: ValueCheckJobCounts | null
  /** The running dry run or real run, or the other job when `busy`. */
  jobId: string | null
  /** The completed dry run (`preview`), kept for the confirm. */
  previewJobId: string | null
  /** Activity count the start route answered, the progress total until the job reports one. */
  total: number
  /** Whether the last started or attached run is a dry run (`cancelled` texts). */
  dryRun: boolean
  /** Selection of the running or previewed Workshop job (`GET /value-jobs/{id}`). */
  selection: ValueCheckJobSelection | null
  /** A cancel was requested for `jobId` and the worker has not stopped yet. */
  cancelRequested: boolean
  /** Problem code of a failed start, if any. */
  errorCode: string | null
}

const IDLE_RUN: ValueCheckRunState = {
  phase: 'idle',
  counts: null,
  jobId: null,
  previewJobId: null,
  total: 0,
  dryRun: false,
  selection: null,
  cancelRequested: false,
  errorCode: null,
}

/**
 * A value re-check over many activities: a dry run first (`checking` →
 * `preview` with its counts), then `confirm()` starts the real run
 * (`applying` → `done`). `none`: nothing matched; `busy`: another value
 * re-check of the user holds the slot (`busyJob` names it, with its origin);
 * `cancelled`: the run stopped on request, finished activities keep their
 * result. A real run that ends (done or cancelled) refreshes everything
 * account-wide; dry runs write nothing and refresh nothing.
 */
export function useValueCheckRun(
  start: (req: ValueCheckRunStart) => Promise<ValueJobAccepted>,
  options: ValueCheckRunOptions = {},
) {
  const qc = useQueryClient()
  const [state, setState] = useState<ValueCheckRunState>(IDLE_RUN)
  const [requesting, setRequesting] = useState(false)
  // The caller's start function may close over changing page state; always use the latest.
  const startRef = useRef(start)
  startRef.current = start
  const stateRef = useRef(state)
  stateRef.current = state
  const confirmFromPreview = options.confirmFromPreview ?? false

  const polled = state.phase === 'checking' || state.phase === 'applying' || state.phase === 'busy'
  const job = useValueJob(polled ? state.jobId : null)
  const data = job.data?.id === state.jobId ? job.data : undefined

  const run = useCallback(async (req: ValueCheckRunStart) => {
    setRequesting(true)
    try {
      const accepted = await startRef.current(req)
      if (!accepted.job_id) {
        setState({ ...IDLE_RUN, phase: 'none' })
        return
      }
      setState(s => ({
        ...IDLE_RUN,
        phase: req.dryRun ? 'checking' : 'applying',
        jobId: accepted.job_id,
        total: accepted.activities,
        dryRun: req.dryRun,
        // The real run keeps the preview's counts and selection until its own arrive.
        counts: req.dryRun ? null : s.counts,
        selection: req.dryRun ? null : s.selection,
        previewJobId: req.dryRun ? null : s.previewJobId,
      }))
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        setState({ ...IDLE_RUN, phase: 'busy', jobId: conflictingValueJobId(err) })
        return
      }
      setState({ ...IDLE_RUN, phase: 'failed', errorCode: valueErrorCode(err) })
    } finally {
      setRequesting(false)
    }
  }, [])

  useEffect(() => {
    if (!data || !isTerminalJobStatus(data.status)) return
    const { phase } = state
    if (phase === 'busy') {
      // The other run ended: the slot is free again.
      setState(IDLE_RUN)
      return
    }
    if (phase !== 'checking' && phase !== 'applying') return
    const dryRun = phase === 'checking'
    const counts = data.value_check ?? null
    if (data.status === 'cancelled') {
      setState(s => ({ ...IDLE_RUN, phase: 'cancelled', counts: counts ?? s.counts, dryRun }))
      if (!dryRun) invalidateAfterValueRun(qc)
      return
    }
    if (data.status === 'failed') {
      setState({ ...IDLE_RUN, phase: 'failed', dryRun })
      // Items written before the run failed changed.
      if (!dryRun) invalidateAfterValueRun(qc)
      return
    }
    if (dryRun) {
      setState(s => ({
        ...IDLE_RUN,
        phase: 'preview',
        counts,
        previewJobId: data.id,
        dryRun: true,
        selection: data.selection ?? s.selection,
        total: s.total,
      }))
    } else {
      setState(s => ({ ...IDLE_RUN, phase: 'done', counts: counts ?? s.counts, selection: s.selection }))
      invalidateAfterValueRun(qc)
    }
  }, [data, state, qc])

  const cancel = useCallback(async (): Promise<ValueCheckCancelResult> => {
    const id = stateRef.current.jobId
    if (!id) return 'notRunning'
    setState(s => (s.jobId === id ? { ...s, cancelRequested: true } : s))
    try {
      const answered = await cancelValueJob(id)
      // The answer is the job itself: a cancelled job ends the phase at once,
      // a running one keeps polling until the worker stops. A poll still in
      // flight must not overwrite it with the older state.
      await qc.cancelQueries({ queryKey: valueJobQueryKey(id) })
      qc.setQueryData(valueJobQueryKey(id), answered)
      return 'requested'
    } catch (err) {
      setState(s => (s.jobId === id ? { ...s, cancelRequested: false } : s))
      if (valueErrorCode(err) === 'value_job_not_running') {
        // Already ended: the next poll reports how.
        qc.invalidateQueries({ queryKey: valueJobQueryKey(id) })
        return 'notRunning'
      }
      return 'failed'
    }
  }, [qc])

  const attach = useCallback(
    (running: ValueJob) => {
      qc.setQueryData(valueJobQueryKey(running.id), running)
      setState({
        ...IDLE_RUN,
        phase: running.dry_run ? 'checking' : 'applying',
        jobId: running.id,
        total: running.progress_total,
        dryRun: !!running.dry_run,
        selection: running.selection ?? null,
        cancelRequested: !!running.cancel_requested,
      })
    },
    [qc],
  )

  const progressTotal = data && data.progress_total > 0 ? data.progress_total : state.total
  return {
    ...state,
    cancelRequested: polled && (state.cancelRequested || !!data?.cancel_requested),
    selection: state.selection ?? (state.phase === 'busy' ? null : (data?.selection ?? null)),
    /** A start or confirm request is in flight. */
    requesting,
    progress: polled ? { current: data?.progress_current ?? 0, total: progressTotal } : null,
    /** The other job while `busy` (with `origin` and `dry_run`), once read. */
    busyJob: state.phase === 'busy' ? (data ?? null) : null,
    start: useCallback(() => run({ dryRun: true }), [run]),
    confirm: useCallback(() => {
      const fromJob = confirmFromPreview ? (stateRef.current.previewJobId ?? undefined) : undefined
      return run({ dryRun: false, fromJob })
    }, [run, confirmFromPreview]),
    cancel,
    attach,
    reset: useCallback(() => setState(IDLE_RUN), []),
  }
}

/**
 * Applying a device's value rules to its existing activities: the value
 * re-check run started through the device-rule route (dry run first, then a
 * plain real run on confirm).
 */
export function useDeviceRuleApply(deviceId: string) {
  const start = useCallback(({ dryRun }: ValueCheckRunStart) => applyDeviceValueRules(deviceId, dryRun), [deviceId])
  return useValueCheckRun(start)
}
