import { useMemo, useState } from 'react'
import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { TASK_RUNS_PAGE_SIZE, cancelTaskRun, fetchTaskRuns, taskRunCursor, type TaskRun } from '@/api/tasks'
import { getCancelErrorToast } from '@/lib/taskLabels'
import { useToast } from '@/lib/toast'

export const RUNS_KEY = ['admin-task-runs'] as const

export interface RunCancelProps {
  cancelPending: string | null
  cancelRequested: ReadonlySet<string>
  onCancel: (run: TaskRun) => void
}

type HistoryOptions = { refetchInterval: number | false } & (
  | { scope: 'system'; includeHidden: boolean }
  | { scope: 'user' }
)

export function useTaskRunHistory(options: HistoryOptions) {
  const { scope, refetchInterval } = options
  const query = useInfiniteQuery({
    queryKey: options.scope === 'system' ? [...RUNS_KEY, scope, options.includeHidden] : [...RUNS_KEY, scope],
    queryFn: ({ pageParam }) =>
      fetchTaskRuns({
        scope,
        ...(options.scope === 'system' ? { include_hidden: options.includeHidden } : {}),
        limit: TASK_RUNS_PAGE_SIZE,
        before: pageParam || undefined,
      }),
    initialPageParam: '',
    getNextPageParam: lastPage =>
      lastPage.length >= TASK_RUNS_PAGE_SIZE ? taskRunCursor(lastPage[lastPage.length - 1]) : undefined,
    refetchInterval,
  })
  const runs = useMemo(() => (query.data?.pages ?? []).flat(), [query.data])
  const runsById = useMemo(() => new Map(runs.map(run => [run.id, run])), [runs])
  return { query, runs, runsById }
}

/** Shared cancellation feedback survives switching between the two histories. */
export function useTaskRunCancellation(): RunCancelProps {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const [cancelPending, setCancelPending] = useState<string | null>(null)
  const [cancelRequested, setCancelRequested] = useState<ReadonlySet<string>>(() => new Set())

  async function handleCancel(run: TaskRun) {
    setCancelPending(run.id)
    try {
      await cancelTaskRun(run.id)
      setCancelRequested(prev => new Set(prev).add(run.id))
      addToast({ type: 'info', title: t('tasks.cancel.requested') })
      void queryClient.invalidateQueries({ queryKey: RUNS_KEY })
    } catch (err) {
      addToast(getCancelErrorToast(err))
      void queryClient.invalidateQueries({ queryKey: RUNS_KEY })
    } finally {
      setCancelPending(null)
    }
  }

  return { cancelPending, cancelRequested, onCancel: handleCancel }
}
