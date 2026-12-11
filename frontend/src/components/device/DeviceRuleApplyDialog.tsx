import { X } from 'lucide-react'
import { type ReactNode, useCallback, useEffect, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { VALUE_RATE_LIMITED_CODE, VALUE_RATE_LIMITED_KEY } from '@/api/valueCheck'
import { dialogPrimaryButton, type NoticeTone, noticeFrame } from '@/components/activity/valueCheckStyles'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { ValueCheckCountList } from '@/components/valueCheck/ValueCheckCountList'
import type { useDeviceRuleApply } from '@/hooks/useActivityValueCheck'
import { useToast } from '@/lib/toast'
import { canStartValueCheck } from '@/lib/valueCheckCounts'
import { cn } from '@/lib/utils'

type DeviceRuleApply = ReturnType<typeof useDeviceRuleApply>

/** Phases in which the dialog is shown; the others are reported next to the trigger. */
export function deviceRuleDialogPhase(phase: DeviceRuleApply['phase']): boolean {
  return phase === 'idle' || phase === 'checking' || phase === 'preview'
}

/**
 * Open state of the apply dialog, shared by the device page and the offer at
 * the activity. The dialog covers the dry run only: once the phase leaves the
 * dialog phases (busy, none, failed, applying) it is closed for good, so a
 * later `idle` (another job freed the slot) does not bring it back.
 */
export function useDeviceRuleDialog(apply: DeviceRuleApply) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [open, setOpen] = useState(false)
  const { phase, requesting, reset, start, cancel } = apply

  useEffect(() => {
    if (!deviceRuleDialogPhase(phase)) setOpen(false)
  }, [phase])

  /** Opens the dialog and starts the dry run. */
  const openAndStart = useCallback(() => {
    reset()
    setOpen(true)
    void start()
  }, [reset, start])

  /**
   * Closes without applying. A running dry run holds the user's single
   * value-check slot, so it is cancelled first (it writes nothing, no
   * confirmation needed). Ignored while the start request is in flight: its
   * job is not known yet and could not be cancelled. Returns whether it closed.
   */
  const close = useCallback((): boolean => {
    if (requesting) return false
    if (phase === 'checking') {
      void cancel().then(result => {
        if (result === 'failed') addToast({ type: 'error', title: t('common.unknownError'), duration: 0 })
      })
    }
    setOpen(false)
    reset()
    return true
  }, [requesting, phase, cancel, reset, addToast, t])

  return { open: open && deviceRuleDialogPhase(phase), openAndStart, close }
}

interface DeviceRuleApplyDialogProps {
  apply: DeviceRuleApply
  /** Closes the dialog without applying (`useDeviceRuleDialog().close`). */
  onClose: () => void
}

/**
 * Confirmation for applying a device's value rules to its existing
 * activities. The caller starts the dry run; the dialog shows its progress,
 * then its counts (the total of changed activities first) and applies on
 * confirm when anything would change.
 * Built on `ModalShell` because `ConfirmModal` takes a plain string message
 * and cannot show the asynchronous counts.
 */
export function DeviceRuleApplyDialog({ apply, onClose }: DeviceRuleApplyDialogProps) {
  const { t } = useTranslation()
  const titleId = useId()
  const [confirming, setConfirming] = useState(false)
  const counts = apply.phase === 'preview' ? apply.counts : null
  const canApply = canStartValueCheck(counts)
  // Pressed buttons stay focusable (aria-disabled, not disabled): a disabled
  // button would drop the keyboard focus out of the dialog.
  const busy = confirming || apply.requesting

  const confirm = async () => {
    if (busy) return
    setConfirming(true)
    try {
      await apply.confirm()
    } finally {
      setConfirming(false)
    }
  }

  return (
    <ModalShell
      onClose={() => {
        if (!busy) onClose()
      }}
      maxWidth="max-w-sm"
      ariaLabelledBy={titleId}
    >
      <div className="space-y-4">
        <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
          {t('valueCheck.deviceRule.applyTitle')}
        </h2>
        <div className="text-sm text-neutral-600 dark:text-neutral-400" aria-live="polite">
          {apply.phase === 'preview' ? (
            <div className="space-y-2">
              {counts && <ValueCheckCountList counts={counts} />}
              {!canApply && <p>{t('valueCheck.deviceRule.noChanges')}</p>}
            </div>
          ) : (
            <p className="flex items-center gap-2">
              <Spinner className="h-4 w-4 text-accent-DEFAULT" />
              {t('valueCheck.deviceRule.applyRunning')}
            </p>
          )}
        </div>
        <div className="flex justify-end gap-2 pt-2">
          <button
            key="close"
            type="button"
            onClick={() => {
              if (!busy) onClose()
            }}
            aria-disabled={busy || undefined}
            className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 aria-disabled:cursor-not-allowed aria-disabled:opacity-50 transition-colors"
          >
            {canApply || apply.phase !== 'preview' ? t('common.cancel') : t('valueCheck.deviceRule.close')}
          </button>
          {canApply && (
            <button
              key="apply"
              type="button"
              onClick={() => void confirm()}
              aria-disabled={busy || undefined}
              className={dialogPrimaryButton}
            >
              {confirming && <Spinner className="h-4 w-4" />}
              {t('valueCheck.deviceRule.applyConfirm')}
            </button>
          )}
        </div>
      </div>
    </ModalShell>
  )
}

/**
 * Outcome of the apply next to its trigger: progress while the rules are
 * applied, then done, no activities, another job running, or failed.
 * Renders nothing in the dialog phases.
 */
export function DeviceRuleApplyStatus({
  apply,
  onClose,
  className,
}: {
  apply: DeviceRuleApply
  /** Close button; default: reset the apply state. */
  onClose?: () => void
  className?: string
}) {
  const { t } = useTranslation()
  if (deviceRuleDialogPhase(apply.phase)) return null
  let tone: NoticeTone = 'neutral'
  let body: ReactNode
  switch (apply.phase) {
    case 'applying':
      body = (
        <span className="inline-flex items-center gap-2">
          <Spinner className="h-4 w-4 text-accent-DEFAULT" />
          {t('valueCheck.deviceRule.applyApplying')}
        </span>
      )
      break
    case 'done':
      body = t('valueCheck.deviceRule.applyDone')
      break
    case 'none':
      body = t('valueCheck.deviceRule.noActivities')
      break
    case 'cancelled':
      // Only another flow cancels a device-rule run (the Workshop's cancel of a busy run).
      body = t('valueCheck.workshop.cancelled')
      break
    case 'busy':
      tone = 'warning'
      body = t('valueCheck.deviceRule.applyBusy')
      break
    case 'failed':
      tone = 'error'
      body = t(
        apply.errorCode === VALUE_RATE_LIMITED_CODE ? VALUE_RATE_LIMITED_KEY : 'valueCheck.deviceRule.applyFailed',
      )
      break
  }
  return (
    <div role="status" className={cn(noticeFrame[tone], 'flex items-start gap-2 px-3 py-2 text-sm', className)}>
      <div className="min-w-0 flex-1 text-neutral-800 dark:text-neutral-200">{body}</div>
      {apply.phase !== 'applying' && (
        <button
          type="button"
          className="cursor-pointer rounded p-0.5 text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200"
          aria-label={t('valueCheck.deviceRule.close')}
          title={t('valueCheck.deviceRule.close')}
          onClick={onClose ?? apply.reset}
        >
          <X className="h-4 w-4" aria-hidden="true" />
        </button>
      )}
    </div>
  )
}
