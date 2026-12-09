import { type ReactNode, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { ValueCheckJobSelection } from '@/api/valueCheck'
import ConfirmModal from '@/components/ConfirmModal'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { ValueCheckCountList } from '@/components/valueCheck/ValueCheckCountList'
import type { useValueCheckRun } from '@/hooks/useActivityValueCheck'
import { isSupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { fmtDateCompact } from '@/lib/format'
import { sportLabel } from '@/lib/sportTaxonomy'
import { useToast } from '@/lib/toast'
import { VALUE_CHECK_SCOPE } from '@/lib/reprocessScopes'
import { canStartValueCheck } from '@/lib/valueCheckCounts'

type ValueCheckRun = ReturnType<typeof useValueCheckRun>

// Pressed buttons are aria-disabled, not disabled, while their request runs:
// a disabled button would drop the keyboard focus out of the dialog.
const primaryButton =
  'cursor-pointer flex items-center gap-2 rounded-lg px-4 py-2 text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed aria-disabled:opacity-50 aria-disabled:cursor-not-allowed transition-colors'
const secondaryButton =
  'cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:cursor-not-allowed disabled:opacity-50 aria-disabled:cursor-not-allowed aria-disabled:opacity-50 transition-colors'
const quietButton =
  'cursor-pointer rounded-lg px-4 py-2 text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors'

interface ValueCheckRunDialogProps {
  run: ValueCheckRun
  /** Automatic correction is switched off in the settings: new hints only. */
  autoCorrectionOff: boolean
  /** Starts a new dry run (after another run freed the slot). */
  onStartPreview: () => void
  /** Closes the dialog; a running dry run or real run goes on in the background. */
  onClose: () => void
}

function ProgressBar({ current, total }: { current: number; total: number }) {
  const pct = total > 0 ? Math.min(100, Math.round((current / total) * 100)) : 0
  return (
    <div className="h-1 overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-700" aria-hidden="true">
      <div className="h-full rounded-full bg-accent-DEFAULT transition-all duration-500" style={{ width: `${pct}%` }} />
    </div>
  )
}

/** Counter and bar of a running job; outside the live region, so the ticks are not announced. */
function Progress({ current, total }: { current: number; total: number }) {
  const { t } = useTranslation()
  return (
    <div className="space-y-1.5">
      <p className="tabular-nums text-neutral-500">{t('valueCheck.workshop.progressCount', { current, total })}</p>
      <ProgressBar current={current} total={total} />
    </div>
  )
}

// The page sends dates as UTC midnight of the picked day.
/** The previewed filter as one line ("Sportart: Radfahren · Dateiformat: FIT"); null for ids or all. */
function useSelectionSummary(selection: ValueCheckJobSelection | null): string | null {
  const { t, i18n } = useTranslation()
  if (selection?.kind !== 'filter') return null
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  const f = selection.filter
  const parts: string[] = []
  const part = (key: string, value: string) =>
    t('valueCheck.workshop.filterPart', { label: t(`workshopOperations.reprocess.filters.${key}`), value })
  if (f.sport_types?.length) {
    parts.push(part('sport', f.sport_types.map(s => sportLabel(s, null, { language })).join(', ')))
  }
  if (f.format) parts.push(part('fileFormat', f.format.toUpperCase()))
  if (f.after) parts.push(part('after', fmtDateCompact(f.after, 'UTC')))
  if (f.before) parts.push(part('before', fmtDateCompact(f.before, 'UTC')))
  return parts.length > 0 ? parts.join(' · ') : null
}

/**
 * The Workshop's value re-check: the dry run's progress, its counts and the
 * start of the real run, the real run's progress, and another run that holds
 * the slot. Built on `ModalShell` because the content arrives asynchronously.
 * Outcomes (done, cancelled, failed) are toasts of the page.
 */
export function ValueCheckRunDialog({ run, autoCorrectionOff, onStartPreview, onClose }: ValueCheckRunDialogProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const titleId = useId()
  const [confirmingOther, setConfirmingOther] = useState(false)
  const [cancelPending, setCancelPending] = useState(false)
  const selectionSummary = useSelectionSummary(run.selection)
  const { phase, counts, progress, busyJob } = run
  const canStart = phase === 'preview' && canStartValueCheck(counts)

  const requestCancel = async () => {
    setCancelPending(true)
    try {
      const result = await run.cancel()
      if (result === 'notRunning') addToast({ type: 'info', title: t('valueCheck.workshop.notRunning') })
      if (result === 'failed') addToast({ type: 'error', title: t('common.unknownError'), duration: 0 })
    } finally {
      setCancelPending(false)
      setConfirmingOther(false)
    }
  }

  // Another flow's real run changes data: cancelling it needs a confirmation.
  const busyNeedsConfirm = !!busyJob && busyJob.dry_run === false && busyJob.origin !== 'workshop'
  const cancelling = run.cancelRequested || cancelPending

  // Keys keep a button from turning into another one on a phase change while
  // it has the focus (a second Enter on "start" must not cancel). The buttons
  // that close without starting share one key, so the focus stays on them.
  const cancelButton = (onClick: () => void) => (
    <button
      key="cancel"
      type="button"
      className={secondaryButton}
      onClick={() => {
        if (!cancelling) onClick()
      }}
      aria-disabled={cancelling || undefined}
    >
      {t('valueCheck.workshop.cancel')}
    </button>
  )
  const closeButton = (
    <button key="close" type="button" className={quietButton} onClick={onClose}>
      {t('common.close')}
    </button>
  )

  // `status` is the live region: it changes with the phase only. Counters and
  // bars go to `detail`, outside of it.
  let status: ReactNode = null
  let detail: ReactNode = null
  let actions: ReactNode = closeButton
  switch (phase) {
    case 'idle':
      status = <p>{t(`reprocessScopes.items.${VALUE_CHECK_SCOPE}.description`)}</p>
      actions = (
        <>
          {closeButton}
          <button
            key="preview"
            type="button"
            className={primaryButton}
            onClick={() => {
              if (!run.requesting) onStartPreview()
            }}
            aria-disabled={run.requesting || undefined}
          >
            {run.requesting && <Spinner className="h-4 w-4" />}
            {t('valueCheck.workshop.previewButton')}
          </button>
        </>
      )
      break
    case 'checking':
      status = (
        <div className="space-y-2">
          <p className="flex items-center gap-2">
            <Spinner className="h-4 w-4 shrink-0 text-accent-DEFAULT" />
            {t('valueCheck.workshop.previewRunning')}
          </p>
          {cancelling && <p className="text-neutral-500">{t('valueCheck.workshop.cancelling')}</p>}
        </div>
      )
      detail = <Progress current={progress?.current ?? 0} total={progress?.total ?? 0} />
      actions = (
        <>
          {closeButton}
          {cancelButton(() => void requestCancel())}
        </>
      )
      break
    case 'preview':
      status = (
        <div className="space-y-3">
          <div>
            <p className="text-neutral-800 dark:text-neutral-200">
              {t('valueCheck.workshop.previewSummary', { count: counts?.processed ?? 0 })}
            </p>
            {selectionSummary && <p className="mt-0.5 text-xs text-neutral-500">{selectionSummary}</p>}
          </div>
          {counts && <ValueCheckCountList counts={counts} />}
          {!canStart && <p>{t('valueCheck.workshop.noChanges')}</p>}
          {counts && counts.errors > 0 && (
            <p className="text-amber-700 dark:text-amber-300">
              {t('valueCheck.workshop.errors', { count: counts.errors })}
            </p>
          )}
          {autoCorrectionOff && <p className="text-xs text-neutral-500">{t('valueCheck.workshop.autoOff')}</p>}
        </div>
      )
      actions = canStart ? (
        <>
          <button
            key="close"
            type="button"
            className={secondaryButton}
            onClick={() => {
              if (!run.requesting) onClose()
            }}
            aria-disabled={run.requesting || undefined}
          >
            {t('common.cancel')}
          </button>
          <button
            key="start"
            type="button"
            className={primaryButton}
            onClick={() => {
              if (!run.requesting) void run.confirm()
            }}
            aria-disabled={run.requesting || undefined}
          >
            {run.requesting && <Spinner className="h-4 w-4" />}
            {t('valueCheck.workshop.startButton')}
          </button>
        </>
      ) : (
        closeButton
      )
      break
    case 'none':
      status = <p>{t('valueCheck.workshop.none')}</p>
      break
    case 'busy': {
      // Neutral until the other job is read (or when its origin has no own text).
      const text =
        busyJob?.origin === 'workshop'
          ? t('valueCheck.workshop.busyWorkshop')
          : busyJob?.origin === 'device_rule'
            ? t('valueCheck.workshop.busyDeviceRule')
            : t('valueCheck.workshop.busyOther')
      status = (
        <div className="space-y-2">
          <p className="text-neutral-800 dark:text-neutral-200">{text}</p>
          {cancelling && <p className="text-neutral-500">{t('valueCheck.workshop.cancelling')}</p>}
        </div>
      )
      detail = busyJob && progress && (
        <div className="space-y-1.5">
          <p className="tabular-nums text-neutral-500">
            {t(busyJob.dry_run ? 'valueCheck.workshop.attachedPreview' : 'valueCheck.workshop.attachedRunning', {
              current: progress.current,
              total: progress.total,
            })}
          </p>
          <ProgressBar current={progress.current} total={progress.total} />
        </div>
      )
      actions = (
        <>
          {closeButton}
          {busyJob && cancelButton(() => (busyNeedsConfirm ? setConfirmingOther(true) : void requestCancel()))}
        </>
      )
      break
    }
    case 'applying':
      status = (
        <div className="space-y-2">
          <p className="flex items-center gap-2 text-neutral-800 dark:text-neutral-200">
            <Spinner className="h-4 w-4 shrink-0 text-accent-DEFAULT" />
            {t('valueCheck.workshop.applying')}
          </p>
          <p className="text-xs text-neutral-500">
            {cancelling ? t('valueCheck.workshop.cancelling') : t('valueCheck.workshop.applyingBackground')}
          </p>
        </div>
      )
      detail = <Progress current={progress?.current ?? 0} total={progress?.total ?? 0} />
      actions = (
        <>
          {closeButton}
          {cancelButton(() => void requestCancel())}
        </>
      )
      break
  }

  return (
    <>
      <ModalShell onClose={onClose} maxWidth="max-w-md" className="mx-4 w-full" labelledBy={titleId}>
        <div className="space-y-4">
          <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
            {t('valueCheck.workshop.dialogTitle')}
          </h2>
          <div className="space-y-3 text-sm text-neutral-600 dark:text-neutral-400">
            <div aria-live="polite">{status}</div>
            {detail}
          </div>
          <div className="flex justify-end gap-2 pt-2">{actions}</div>
        </div>
      </ModalShell>
      {confirmingOther && (
        <ConfirmModal
          title={t('valueCheck.workshop.cancelOtherTitle')}
          message={t('valueCheck.workshop.cancelOtherMessage')}
          confirmLabel={t('valueCheck.workshop.cancel')}
          cancelLabel={t('common.back')}
          confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
          isPending={cancelPending}
          onConfirm={() => void requestCancel()}
          onClose={() => setConfirmingOther(false)}
        />
      )}
    </>
  )
}
