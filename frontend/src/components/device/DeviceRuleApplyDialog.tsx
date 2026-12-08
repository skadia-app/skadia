import { X } from 'lucide-react'
import { type ReactNode, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { ValueMetricCounts } from '@/api/valueCheck'
import { type NoticeTone, noticeFrame } from '@/components/activity/valueCheckStyles'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import type { useDeviceRuleApply } from '@/hooks/useActivityValueCheck'
import { cn } from '@/lib/utils'

type DeviceRuleApply = ReturnType<typeof useDeviceRuleApply>

const COUNT_KEYS: { field: keyof ValueMetricCounts; key: string }[] = [
  { field: 'device_rule', key: 'deviceRule' },
  { field: 'auto', key: 'auto' },
  { field: 'hints', key: 'hints' },
  { field: 'removals', key: 'removals' },
]

/** Phases in which the dialog is shown; the others are reported next to the trigger. */
export function deviceRuleDialogPhase(phase: DeviceRuleApply['phase']): boolean {
  return phase === 'idle' || phase === 'checking' || phase === 'preview'
}

interface DeviceRuleApplyDialogProps {
  apply: DeviceRuleApply
  /** Closes the dialog without applying (the dry run changed nothing). */
  onClose: () => void
}

/**
 * Confirmation for applying a device's value rules to its existing
 * activities. The caller starts the dry run; the dialog shows its progress,
 * then one line per count kind (never summed) and applies on confirm.
 * Built on `ModalShell` because `ConfirmModal` takes a plain string message
 * and cannot show the asynchronous counts.
 */
export function DeviceRuleApplyDialog({ apply, onClose }: DeviceRuleApplyDialogProps) {
  const { t } = useTranslation()
  const [confirming, setConfirming] = useState(false)
  const counts = apply.phase === 'preview' ? apply.counts : null
  const countLines = counts ? COUNT_KEYS.filter(c => counts[c.field] > 0) : []
  const canApply = apply.phase === 'preview' && countLines.length > 0

  const confirm = async () => {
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
        if (!confirming) onClose()
      }}
      maxWidth="max-w-sm"
    >
      <div className="space-y-4">
        <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
          {t('valueCheck.deviceRule.applyTitle')}
        </h2>
        <div className="text-sm text-neutral-600 dark:text-neutral-400" aria-live="polite">
          {apply.phase === 'preview' ? (
            countLines.length > 0 ? (
              <ul className="list-disc space-y-1 pl-5">
                {countLines.map(c => (
                  <li key={c.field}>{t(`valueCheck.deviceRule.count.${c.key}`, { count: counts?.[c.field] ?? 0 })}</li>
                ))}
              </ul>
            ) : (
              <p>{t('valueCheck.deviceRule.noChanges')}</p>
            )
          ) : (
            <p className="flex items-center gap-2">
              <Spinner className="h-4 w-4 text-accent-DEFAULT" />
              {t('valueCheck.deviceRule.applyRunning')}
            </p>
          )}
        </div>
        <div className="flex justify-end gap-2 pt-2">
          <button
            type="button"
            onClick={onClose}
            disabled={confirming}
            className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:cursor-not-allowed disabled:opacity-50 transition-colors"
          >
            {canApply || apply.phase !== 'preview' ? t('common.cancel') : t('valueCheck.deviceRule.close')}
          </button>
          {canApply && (
            <button
              type="button"
              onClick={() => void confirm()}
              disabled={confirming}
              className="cursor-pointer flex items-center gap-2 rounded-lg px-4 py-2 text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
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
    case 'busy':
      tone = 'warning'
      body = t('valueCheck.deviceRule.applyBusy')
      break
    case 'failed':
      tone = 'error'
      body = t('valueCheck.deviceRule.applyFailed')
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
