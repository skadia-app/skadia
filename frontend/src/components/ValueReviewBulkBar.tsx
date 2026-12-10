import { skipToken, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import { fetchActiveJobs } from '@/api/jobs'
import {
  bulkValueDecisions,
  conflictingValueJobId,
  findRunningValueBulkJob,
  isTerminalJobStatus,
  type ValueBulkAction,
  VALUE_RATE_LIMITED_CODE,
  VALUE_RATE_LIMITED_KEY,
  valueErrorCode,
} from '@/api/valueCheck'
import { primaryButtonXs, secondaryButtonXs } from '@/components/activity/valueCheckStyles'
import { Spinner } from '@/components/ui/Spinner'
import { useValueJob } from '@/hooks/useActivityValueCheck'
import { useToast } from '@/lib/toast'
import { invalidateAfterValueRun } from '@/lib/valueCheckInvalidation'
import { valueJobQueryKey } from '@/lib/valueCheckQueryKeys'

// The bulk job the list follows, kept in the query cache (never fetched): the
// bar renders as two instances (on its own without a selection, inside the
// selection bar with one), and a running job must survive the switch between
// them and the bar being hidden for a while.
const BULK_JOB_KEY = ['value-review-bulk-job'] as const

const ACTIONS: {
  action: Exclude<ValueBulkAction, 'revert_auto'>
  label: string
  /** Help text without a selection (every open entry) and with one. */
  help: string
  helpSelected: string
  /** The one filled button: confirming keeps values the check already set. */
  primary?: boolean
}[] = [
  {
    action: 'acknowledge',
    label: 'valueCheck.list.bulkConfirm',
    help: 'valueCheck.list.bulkConfirmHelp',
    helpSelected: 'valueCheck.list.bulkConfirmHelpSelected',
    primary: true,
  },
  {
    action: 'apply_suggested',
    label: 'valueCheck.list.bulkApply',
    help: 'valueCheck.list.bulkApplyHelp',
    helpSelected: 'valueCheck.list.bulkApplyHelpSelected',
  },
  {
    action: 'ignore',
    label: 'valueCheck.list.bulkIgnore',
    help: 'valueCheck.list.bulkIgnoreHelp',
    helpSelected: 'valueCheck.list.bulkIgnoreHelpSelected',
  },
]

interface Props {
  /** Selected activity ids; empty means every open entry of the user. */
  selectedIds: string[]
  /**
   * Rendered as a row inside the list's selection bar (with a selection), so
   * only one bar shows; otherwise as its own sticky bar.
   */
  embedded?: boolean
  onDone?: () => void
}

/**
 * Bulk decisions for the "value check open" list filter. With a selection the
 * request carries the ids and the actions sit in the selection bar; without
 * one they cover every open entry of the account, whatever the other list
 * filters are (the request has no filter parameters), and the bar says so.
 */
export default function ValueReviewBulkBar({ selectedIds, embedded = false, onDone }: Props) {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const { addToast } = useToast()
  const [starting, setStarting] = useState(false)
  const { data: followed } = useQuery<string | null>({
    queryKey: BULK_JOB_KEY,
    queryFn: skipToken,
    staleTime: Number.POSITIVE_INFINITY,
  })
  const jobId = followed ?? null
  const job = useValueJob(jobId)
  const data = job.data

  // Re-attach once per mount to a bulk job that is still running (started
  // here before a reload, in another tab, or the settings reset): it holds the
  // user's single bulk slot, so the actions wait for it. Reads the shared
  // active-jobs cache without becoming a second completion observer.
  const { data: active } = useQuery({
    queryKey: ['active-jobs'],
    queryFn: fetchActiveJobs,
    staleTime: 30_000,
  })
  const attachChecked = useRef(false)
  useEffect(() => {
    if (attachChecked.current || !active) return
    attachChecked.current = true
    if (qc.getQueryData(BULK_JOB_KEY)) return
    // The list may lag: follow only a job that is still running, so a job
    // this bar has already reported is not reported twice. A job that is not
    // followed here still shows in the job indicator; a start answers 409
    // and attaches then.
    void findRunningValueBulkJob(active.jobs).then(found => {
      if (!found || qc.getQueryData(BULK_JOB_KEY)) return
      qc.setQueryData(valueJobQueryKey(found.id), found)
      qc.setQueryData(BULK_JOB_KEY, found.id)
    })
  }, [active, qc])

  useEffect(() => {
    if (!jobId || !data || data.id !== jobId || !isTerminalJobStatus(data.status)) return
    qc.setQueryData(BULK_JOB_KEY, null)
    if (data.status !== 'completed') {
      addToast({
        type: 'error',
        title: t('valueCheck.errors.generic'),
        duration: 0,
      })
      // Items decided before the job stopped changed.
      invalidateAfterValueRun(qc)
      return
    }
    const counts = data.value_bulk
    // Queued items are changed by the follow-up transition job; they count as
    // processed as much as the ones written at once.
    const processed = (counts?.changed ?? 0) + (counts?.queued ?? 0)
    const skipped = counts?.skipped ?? 0
    const errors = counts?.errors ?? 0
    if (processed + skipped > 0) {
      // Two counts, each with its own plural form: the skipped ones in the message.
      addToast({
        type: 'success',
        title: t('valueCheck.list.bulkDone', { count: processed }),
        ...(skipped > 0 ? { message: t('valueCheck.list.bulkSkipped', { count: skipped }) } : {}),
      })
    } else if (errors === 0) {
      addToast({ type: 'info', title: t('valueCheck.list.bulkNone') })
    }
    if (errors > 0) {
      addToast({ type: 'warning', title: t('valueCheck.list.bulkErrors', { count: errors }), duration: 0 })
    }
    invalidateAfterValueRun(qc)
    onDone?.()
  }, [jobId, data, addToast, t, qc, onDone])

  async function start(action: ValueBulkAction) {
    setStarting(true)
    try {
      const accepted = await bulkValueDecisions(
        selectedIds.length > 0 ? { action, activity_ids: selectedIds } : { action },
      )
      if (!accepted.job_id) {
        addToast({ type: 'info', title: t('valueCheck.list.bulkNone') })
        return
      }
      qc.setQueryData(BULK_JOB_KEY, accepted.job_id)
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        const running = conflictingValueJobId(err)
        // Another bulk job holds the slot: follow it and report when it ends.
        if (running) qc.setQueryData(BULK_JOB_KEY, running)
        addToast({
          type: 'info',
          title: t('valueCheck.errors.alreadyRunning'),
        })
      } else if (valueErrorCode(err) === VALUE_RATE_LIMITED_CODE) {
        addToast({ type: 'warning', title: t(VALUE_RATE_LIMITED_KEY) })
      } else {
        addToast({
          type: 'error',
          title: t('valueCheck.errors.generic'),
          duration: 0,
        })
      }
    } finally {
      setStarting(false)
    }
  }

  const busy = starting || jobId !== null
  const scoped = selectedIds.length > 0

  const actions = (
    <>
      {busy && (
        <span className="flex items-center gap-2 self-center text-xs text-neutral-500 dark:text-neutral-400">
          <Spinner className="h-4 w-4 text-accent-DEFAULT" />
          {t('valueCheck.list.bulkRunning')}
        </span>
      )}
      {ACTIONS.map(({ action, label, help, helpSelected, primary }) => (
        <div key={action} className="flex max-w-56 flex-col gap-1">
          <button
            type="button"
            onClick={() => void start(action)}
            disabled={busy}
            className={primary ? primaryButtonXs : secondaryButtonXs}
          >
            {t(label)}
          </button>
          <span className="text-xs text-neutral-500 dark:text-neutral-400">{t(scoped ? helpSelected : help)}</span>
        </div>
      ))}
    </>
  )

  if (embedded) {
    return (
      <div className="flex basis-full flex-wrap items-start gap-3 border-t border-neutral-100 pt-3 dark:border-neutral-800">
        <span className="mr-auto self-center text-xs font-medium text-neutral-600 dark:text-neutral-400">
          {t('valueCheck.list.selectionLabel')}
        </span>
        {actions}
      </div>
    )
  }

  return (
    <div className="sticky bottom-0 z-20 flex flex-wrap items-start gap-3 border-t border-neutral-200 bg-white px-4 py-3 shadow-[0_-4px_12px_rgba(0,0,0,0.08)] dark:border-neutral-800 dark:bg-neutral-900">
      <div className="mr-auto max-w-sm">
        <div className="text-sm font-medium text-neutral-700 dark:text-neutral-300">{t('valueCheck.list.allOpen')}</div>
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('valueCheck.list.allOpenScope')}</p>
      </div>
      {actions}
    </div>
  )
}
