import { type QueryClient, skipToken, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ApiError } from '@/api/client'
import {
  type ActivityDetail,
  acknowledgeValueDecision,
  applyDeviceValueRules,
  deleteValueDecision,
  fetchValueCheck,
  fetchValueCheckStatus,
  fetchValueJob,
  isTerminalJobStatus,
  isValueJobStarted,
  putValueDecision,
  VALUE_METRICS,
  type ValueCheck,
  type ValueJob,
  type ValueJobStarted,
  type ValueMetricCounts,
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
  invalidateValueCheck,
  type ValueInvalidationContext,
} from '@/lib/valueCheckInvalidation'
import { demReasonKey, metricKey, transitionFailureKey } from '@/lib/valueCheckLabels'

// Status polling (light status read): fast at first, slower after a minute,
// never in a background tab, and not longer than 15 minutes per pending state.
export const STATUS_FAST_INTERVAL_MS = 3_000
export const STATUS_SLOW_INTERVAL_MS = 10_000
export const STATUS_FAST_PHASE_MS = 60_000
export const STATUS_POLL_LIMIT_MS = 15 * 60_000
/** After a 202 the transition may not be visible yet: poll this long regardless. */
export const EXPECT_CHANGE_WINDOW_MS = 15_000
export const VALUE_JOB_INTERVAL_MS = 2_000

export const valueCheckQueryKey = (id: string | undefined) => ['activity-value-check', id] as const
export const valueCheckStatusQueryKey = (id: string | undefined) => ['activity-value-check-status', id] as const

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

/**
 * The value check of one activity (`null` for a multisport parent,
 * `undefined` while not loaded yet). Seeded from the cached detail when that
 * carries the value check, always refetched on mount. While a transition or
 * the derived recompute is pending, or shortly after a 202, the light status
 * read is polled and the full read refetched once per change.
 *
 * Call once per page and pass the result down: each call runs its own polling
 * bookkeeping.
 */
export function useActivityValueCheck(id: string | undefined): ValueCheck | null | undefined {
  const qc = useQueryClient()
  const full = useQuery({
    queryKey: valueCheckQueryKey(id),
    queryFn: () => fetchValueCheck(id as string),
    enabled: !!id,
    staleTime: 0,
    initialData: () => seedFromDetail(qc, id)?.data,
    initialDataUpdatedAt: () => seedFromDetail(qc, id)?.at,
  })
  const valueCheck = full.data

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
    const statusPrint = valueCheckFingerprint(statusData)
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
 */
export function useValueCheckSettle(
  id: string | undefined,
  valueCheck: ValueCheck | null | undefined,
  ctx: ValueInvalidationContext = {},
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
  }, [qc, id, valueCheck, t, addToast])
}

type DecisionRequest =
  | { kind: 'put'; metric: ValueMetricName; body: { source: ValueSource; source_activity_id?: string } }
  | { kind: 'clear'; metric: ValueMetricName }
  | { kind: 'acknowledge'; metric: ValueMetricName }

export interface ValueDecisionCallOptions {
  /** Called with the new value check (200) or the started job (202). */
  onSuccess?: (result: ValueCheck | ValueJobStarted) => void
}

/** Decision calls of one activity, each with the metric's current version as `If-Match`. */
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
      }
    },
    onSuccess: (result, req) => {
      if (isValueJobStarted(result)) {
        expectChange(qc, id)
        invalidateValueCheck(qc, id)
        addToast({ type: 'info', title: t('valueCheck.notice.started', { metric: t(metricKey(req.metric)) }) })
        return
      }
      qc.setQueryData(valueCheckQueryKey(id), result)
      invalidateAfterValueDecision(qc, id, ctxRef.current)
    },
    onError: err => {
      const status = err instanceof ApiError ? err.status : 0
      const code = valueErrorCode(err)
      if (status === 409 && code === 'value_decision_version_conflict') {
        invalidateValueCheck(qc, id)
        addToast({ type: 'info', title: t('valueCheck.errors.versionConflict') })
        return
      }
      if (status === 409 && code === 'split_in_progress') {
        invalidateValueCheck(qc, id)
        addToast({ type: 'info', title: t('valueCheck.errors.splitInProgress') })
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
    ) => mutate({ kind: 'put', metric, body }, { onSuccess: options?.onSuccess }),
    [mutate],
  )
  const clear = useCallback(
    (metric: ValueMetricName, options?: ValueDecisionCallOptions) =>
      mutate({ kind: 'clear', metric }, { onSuccess: options?.onSuccess }),
    [mutate],
  )
  const acknowledge = useCallback(
    (metric: ValueMetricName, options?: ValueDecisionCallOptions) =>
      mutate({ kind: 'acknowledge', metric }, { onSuccess: options?.onSuccess }),
    [mutate],
  )

  return {
    put,
    clear,
    acknowledge,
    /** Metric of the request in flight, else null. */
    pendingMetric: mutation.isPending ? (mutation.variables?.metric ?? null) : null,
  }
}

/**
 * Status of a value job (`value_check`, `value_bulk`) while it runs; polling
 * stops at a terminal status or on unmount. Progress outside the page is the
 * active-jobs indicator.
 */
export function useValueJob(jobId: string | null | undefined) {
  return useQuery({
    queryKey: ['value-job', jobId],
    queryFn: () => fetchValueJob(jobId as string),
    enabled: !!jobId,
    staleTime: 0,
    refetchInterval: query => {
      const data = query.state.data as ValueJob | undefined
      return data && isTerminalJobStatus(data.status) ? false : VALUE_JOB_INTERVAL_MS
    },
  })
}

export type DeviceRuleApplyPhase = 'idle' | 'checking' | 'preview' | 'none' | 'applying' | 'done' | 'busy' | 'failed'

export interface DeviceRuleApplyState {
  phase: DeviceRuleApplyPhase
  /** Dry-run counts per activity (`preview`, `done`): one line each, never summed. */
  counts: ValueMetricCounts | null
  /** Running job: the dry run, the apply, or the other job when `busy`. */
  jobId: string | null
}

const IDLE_APPLY: DeviceRuleApplyState = { phase: 'idle', counts: null, jobId: null }

/**
 * Applying a device's value rules to its existing activities: a dry run
 * first (`preview` with separate counts), then `confirm()` applies.
 * `none`: the device has no activities; `busy`: a value check job of the
 * user is running already.
 */
export function useDeviceRuleApply(deviceId: string, openActivityId?: string) {
  const qc = useQueryClient()
  const [state, setState] = useState<DeviceRuleApplyState>(IDLE_APPLY)
  const job = useValueJob(state.phase === 'checking' || state.phase === 'applying' ? state.jobId : null)

  const startJob = useCallback(
    async (dryRun: boolean) => {
      try {
        const accepted = await applyDeviceValueRules(deviceId, dryRun)
        if (!accepted.job_id) {
          setState({ phase: 'none', counts: null, jobId: null })
          return
        }
        setState(s => ({ phase: dryRun ? 'checking' : 'applying', counts: s.counts, jobId: accepted.job_id }))
      } catch (err) {
        if (err instanceof ApiError && err.status === 409) {
          const runningId = err.json?.job_id
          const running = typeof runningId === 'string' && runningId !== '' ? runningId : null
          setState({ phase: 'busy', counts: null, jobId: running })
          return
        }
        setState({ phase: 'failed', counts: null, jobId: null })
      }
    },
    [deviceId],
  )

  const data = job.data
  useEffect(() => {
    if (!data || data.id !== state.jobId || !isTerminalJobStatus(data.status)) return
    if (data.status === 'failed' || data.status === 'cancelled') {
      setState({ phase: 'failed', counts: null, jobId: null })
      return
    }
    if (state.phase === 'checking') {
      setState({ phase: 'preview', counts: data.value_check?.activities ?? null, jobId: null })
    } else if (state.phase === 'applying') {
      setState(s => ({ phase: 'done', counts: data.value_check?.activities ?? s.counts, jobId: null }))
      // Totals of the device's activities may have changed.
      for (const key of ['activities', 'activities-infinite', 'analytics', 'gear']) {
        qc.invalidateQueries({ queryKey: [key] })
      }
      if (openActivityId) invalidateValueCheck(qc, openActivityId)
    }
  }, [data, state.jobId, state.phase, qc, openActivityId])

  return {
    ...state,
    start: useCallback(() => startJob(true), [startJob]),
    confirm: useCallback(() => startJob(false), [startJob]),
    reset: useCallback(() => setState(IDLE_APPLY), []),
  }
}
