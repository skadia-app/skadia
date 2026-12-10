import { useQueryClient } from '@tanstack/react-query'
import { Undo2 } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import {
  bulkValueDecisions,
  findRunningValueBulkJob,
  isTerminalJobStatus,
  VALUE_RATE_LIMITED_CODE,
  VALUE_RATE_LIMITED_KEY,
  valueErrorCode,
} from '@/api/valueCheck'
import ConfirmModal from '@/components/ConfirmModal'
import Toggle from '@/components/Toggle'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { Spinner } from '@/components/ui/Spinner'
import { VALUE_RESULT_TOAST_MS, useValueJob } from '@/hooks/useActivityValueCheck'
import { useEnrichmentSettings } from '@/lib/useEnrichmentSettings'
import { useToast } from '@/lib/toast'
import { useActiveJobs } from '@/lib/useActiveJobs'
import { invalidateAfterValueRun } from '@/lib/valueCheckInvalidation'

/**
 * Value check settings: the global switch for automatic corrections (affects
 * new imports only; existing corrections stay) and the separate action that
 * resets every automatic correction to the imported value. Device rules and
 * the user's own decisions are kept by the reset.
 */
export function ValuePlausibilitySettingsSection() {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const { addToast } = useToast()
  const { settings, isLoading, isError, mutation } = useEnrichmentSettings()
  const [confirmOpen, setConfirmOpen] = useState(false)
  const [starting, setStarting] = useState(false)
  const [jobId, setJobId] = useState<string | null>(null)
  const job = useValueJob(jobId)

  // Re-attach once on mount to a revert that is still running (e.g. after
  // navigating away). Other bulk actions are not followed here.
  const { jobs: activeJobs, loaded: activeJobsLoaded } = useActiveJobs()
  const attachCheckedRef = useRef(false)
  useEffect(() => {
    if (attachCheckedRef.current || !activeJobsLoaded) return
    attachCheckedRef.current = true
    // A job that is not followed here still shows in the job indicator.
    void findRunningValueBulkJob(activeJobs).then(found => {
      if (found?.action === 'revert_auto') setJobId(current => current ?? found.id)
    })
  }, [activeJobs, activeJobsLoaded])

  // Automatic correction is on unless the user switched it off, so it reads as
  // on until the settings have loaded. The switch stays disabled until then,
  // and when they failed to load: flipping a state the user has never seen
  // would overwrite the stored one blindly.
  const enabled = settings?.enable_value_auto_correction ?? true

  const data = job.data
  useEffect(() => {
    if (!jobId || !data || data.id !== jobId || !isTerminalJobStatus(data.status)) return
    setJobId(null)
    if (data.status !== 'completed') {
      addToast({ type: 'error', title: t('valueCheck.settings.revertAllFailed'), duration: 0 })
      // Items reverted before the job stopped changed.
      invalidateAfterValueRun(qc)
      return
    }
    const counts = data.value_bulk
    // Queued items are reset by the follow-up transition job; they belong to
    // the reverted set as much as the ones written at once.
    const reset = (counts?.changed ?? 0) + (counts?.queued ?? 0)
    const errors = counts?.errors ?? 0
    if (reset > 0) {
      addToast({
        type: 'success',
        title: t('valueCheck.settings.revertAllDone', { count: reset }),
        message: t('valueCheck.notice.revertOpenNote', { count: reset }),
        duration: VALUE_RESULT_TOAST_MS,
      })
    } else if (errors === 0) {
      addToast({ type: 'info', title: t('valueCheck.settings.revertAllNone') })
    }
    if (errors > 0) {
      addToast({ type: 'warning', title: t('valueCheck.settings.revertAllErrors', { count: errors }), duration: 0 })
    }
    // Totals of any number of activities may have changed.
    invalidateAfterValueRun(qc)
  }, [jobId, data, addToast, t, qc])

  async function startRevert() {
    setStarting(true)
    try {
      const accepted = await bulkValueDecisions({ action: 'revert_auto' })
      setConfirmOpen(false)
      if (!accepted.job_id) {
        addToast({ type: 'info', title: t('valueCheck.settings.revertAllNone') })
        return
      }
      setJobId(accepted.job_id)
    } catch (err) {
      setConfirmOpen(false)
      if (err instanceof ApiError && err.status === 409) {
        addToast({ type: 'info', title: t('valueCheck.errors.alreadyRunning') })
      } else if (valueErrorCode(err) === VALUE_RATE_LIMITED_CODE) {
        addToast({ type: 'warning', title: t(VALUE_RATE_LIMITED_KEY) })
      } else {
        addToast({ type: 'error', title: t('valueCheck.settings.revertAllFailed'), duration: 0 })
      }
    } finally {
      setStarting(false)
    }
  }

  const running = jobId !== null

  return (
    <SettingsSection title={t('valueCheck.settings.title')} description={t('valueCheck.settings.description')}>
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0">
          <div className="text-sm font-medium text-neutral-800 dark:text-neutral-200">
            {t('valueCheck.settings.autoCorrection')}
          </div>
          <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
            {t('valueCheck.settings.autoCorrectionHelp')}
          </p>
        </div>
        <Toggle
          checked={enabled}
          onChange={checked => mutation.mutate({ enable_value_auto_correction: checked })}
          disabled={isLoading || isError || mutation.isPending}
          aria-label={t('valueCheck.settings.autoCorrection')}
        />
      </div>

      <div className="border-t border-neutral-100 pt-4 dark:border-neutral-800">
        <button
          type="button"
          onClick={() => setConfirmOpen(true)}
          disabled={running || starting}
          className="inline-flex cursor-pointer items-center gap-2 rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
        >
          {running ? <Spinner className="h-4 w-4" /> : <Undo2 className="h-4 w-4" aria-hidden="true" />}
          {running ? t('valueCheck.settings.revertAllRunning') : t('valueCheck.settings.revertAll')}
        </button>
      </div>

      {/* Red confirm (ConfirmModal default): the reset discards every automatic
          decision and its confirmation; they do not come back on their own. */}
      {confirmOpen && (
        <ConfirmModal
          title={t('valueCheck.settings.revertAll')}
          message={t('valueCheck.settings.revertAllConfirm')}
          confirmLabel={t('valueCheck.settings.revertAll')}
          isPending={starting}
          onConfirm={() => void startRevert()}
          onClose={() => {
            if (!starting) setConfirmOpen(false)
          }}
        />
      )}
    </SettingsSection>
  )
}
