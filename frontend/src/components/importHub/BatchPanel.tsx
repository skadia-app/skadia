import { useEffect, useRef } from 'react'
import type { TFunction } from 'i18next'
import { useTranslation } from 'react-i18next'
import { Ban, X } from 'lucide-react'
import { importReasonLabel } from '@/lib/importDiagnostics'
import {
  summarizeBatch,
  isClearableEntry,
  type UploadBatchEntry,
  type UploadEntryState,
} from '@/lib/activityUploadBatch'
import { CheckIcon, SpinnerIcon } from './icons'
import type { UploadState } from './uploadState'

function EntryStateIcon({ state }: { state: UploadEntryState }) {
  switch (state) {
    case 'waiting':
      return (
        <span
          aria-hidden="true"
          className="w-3.5 h-3.5 shrink-0 mt-0.5 rounded-full border-2 border-neutral-300 dark:border-neutral-600 box-border"
        />
      )
    case 'processing':
      return <SpinnerIcon className="w-3.5 h-3.5 shrink-0 mt-0.5 animate-spin text-accent-DEFAULT" />
    case 'imported':
    case 'updated':
      return <CheckIcon className="w-3.5 h-3.5 shrink-0 mt-0.5 text-green-500" />
    case 'processed':
      return <CheckIcon className="w-3.5 h-3.5 shrink-0 mt-0.5 text-sky-500" />
    case 'duplicate':
      return <CheckIcon className="w-3.5 h-3.5 shrink-0 mt-0.5 text-neutral-400" />
    case 'unsupported':
      return (
        <span aria-hidden="true" className="w-3.5 h-3.5 shrink-0 mt-0.5 text-amber-500 font-bold leading-none">
          ✕
        </span>
      )
    case 'failed':
      return (
        <span aria-hidden="true" className="w-3.5 h-3.5 shrink-0 mt-0.5 text-red-500 font-bold leading-none">
          ✕
        </span>
      )
    case 'cancelled':
      return <Ban aria-hidden="true" className="w-3.5 h-3.5 shrink-0 mt-0.5 text-neutral-400" />
  }
}

// Marks the cancel button of an entry with the entry's position in the list.
export const CANCEL_ENTRY_ATTRIBUTE = 'data-cancel-entry'

function BatchEntryList({
  entries,
  onCancelEntry,
  onOpenActivity,
}: {
  entries: UploadBatchEntry[]
  onCancelEntry: (index: number) => void
  onOpenActivity: (path: string) => void
}) {
  const { t } = useTranslation()
  const listRef = useRef<HTMLUListElement>(null)
  const processingIndex = entries.findIndex(entry => entry.state === 'processing')
  // Keep the file being processed in view without moving focus.
  useEffect(() => {
    if (processingIndex < 0) return
    const item = listRef.current?.children[processingIndex]
    item?.scrollIntoView?.({ block: 'nearest' })
  }, [processingIndex])
  const stateLabels: Record<UploadEntryState, string> = {
    waiting: t('importHub.batch.state.waiting'),
    processing: t('importHub.batch.state.processing'),
    imported: t('importHub.batch.state.imported'),
    updated: t('importHub.batch.state.updated'),
    processed: t('importHub.batch.state.processed'),
    duplicate: t('importHub.batch.state.duplicate'),
    unsupported: t('importHub.unsupportedFormatShort'),
    failed: t('importHub.batch.state.failed'),
    cancelled: t('importHub.batch.state.cancelled'),
  }

  return (
    <ul ref={listRef} className="space-y-1.5 max-h-52 overflow-y-auto pr-1">
      {entries.map((entry, i) => (
        <li key={i} className="flex items-start gap-2 text-xs">
          <EntryStateIcon state={entry.state} />
          <span className="min-w-0 flex-1 text-neutral-600 dark:text-neutral-300">
            <span className="block font-medium truncate" title={entry.filename}>
              {entry.filename}
            </span>
            <span className="block text-neutral-500 dark:text-neutral-400">
              {stateLabels[entry.state]}
              {entry.activityId && (
                <>
                  {' · '}
                  <button
                    onClick={() => onOpenActivity(`/activities/${entry.activityId}`)}
                    className="cursor-pointer text-accent-DEFAULT hover:underline"
                  >
                    {t('importHub.openActivity')}
                  </button>
                </>
              )}
            </span>
            {entry.editsKept && (
              <span className="block text-neutral-500 dark:text-neutral-400">{t('importHub.batch.editsKept')}</span>
            )}
            {(entry.error || entry.httpStatus !== undefined) && (
              <span className="block text-red-600 dark:text-red-400 break-words line-clamp-3">
                {entry.error
                  ? importReasonLabel(entry.error, t)
                  : t('importHub.batch.errorHttp', { status: entry.httpStatus })}
              </span>
            )}
          </span>
          {entry.state === 'waiting' && (
            <button
              type="button"
              onClick={() => onCancelEntry(i)}
              aria-label={t('importHub.batch.cancelFile', { filename: entry.filename })}
              title={t('importHub.batch.cancelFile', { filename: entry.filename })}
              {...{ [CANCEL_ENTRY_ATTRIBUTE]: i }}
              className="cursor-pointer shrink-0 rounded p-1.5 text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 hover:bg-neutral-200 dark:hover:bg-neutral-700 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT transition-colors"
            >
              <X aria-hidden="true" className="w-3.5 h-3.5" />
            </button>
          )}
        </li>
      ))}
    </ul>
  )
}

/** Texts of a batch, shared by its visible heading and the announcement. */
function describeBatch(entries: readonly UploadBatchEntry[], t: TFunction) {
  const summary = summarizeBatch(entries)
  // Cancelled files were never sent, so they do not count as processed.
  const total = summary.total - summary.cancelled
  const settled = summary.settled - summary.cancelled
  const breakdown = [
    summary.imported > 0 && t('importHub.batch.summary.imported', { count: summary.imported }),
    summary.updated > 0 && t('importHub.batch.summary.updated', { count: summary.updated }),
    summary.processed > 0 && t('importHub.batch.summary.processed', { count: summary.processed }),
    summary.duplicate > 0 && t('importHub.batch.summary.duplicate', { count: summary.duplicate }),
    summary.unsupported > 0 && t('importHub.batch.summary.unsupported', { count: summary.unsupported }),
    summary.failed > 0 && t('importHub.batch.summary.failed', { count: summary.failed }),
    summary.cancelled > 0 && t('importHub.batch.summary.cancelled', { count: summary.cancelled }),
  ]
    .filter(Boolean)
    .join(' · ')
  return {
    finished: summary.finished,
    total,
    settled,
    progressText: t('importHub.batch.progress', { completed: settled, count: total }),
    // With nothing but cancelled files, "0 files processed" would say less than the breakdown.
    finishedText: total > 0 ? t('importHub.batch.finished', { count: total }) : '',
    breakdown,
  }
}

/** The only live region: changes when the batch size changes and once when it ends, not per file. */
export function UploadAnnouncement({ state }: { state: UploadState }) {
  const { t } = useTranslation()
  const entries = state.type === 'idle' ? [] : (state.run ?? (state.type === 'batch' ? state.entries : []))
  const { finished, total, finishedText, breakdown } = describeBatch(entries, t)
  let text = ''
  if (finished) {
    text = t('importHub.batch.announce.finished', { details: [finishedText, breakdown].filter(Boolean).join(' · ') })
  } else if (total > 0) {
    text = t('importHub.batch.announce.running', { count: total })
  }
  return (
    <div role="status" aria-live="polite" className="sr-only">
      {text}
    </div>
  )
}

function BatchProgress({ entries }: { entries: UploadBatchEntry[] }) {
  const { t } = useTranslation()
  const { finished, total, settled, progressText, finishedText, breakdown } = describeBatch(entries, t)
  const percent = Math.round((settled / total) * 100)

  return (
    <div className="space-y-1.5">
      {/* Visual counter only; the progressbar below exposes the value to assistive technology. */}
      <div aria-hidden="true" className="text-xs font-medium text-neutral-700 dark:text-neutral-200">
        {(!finished || finishedText) && <span className="block">{finished ? finishedText : progressText}</span>}
        {finished && breakdown && (
          <span className="block font-normal text-neutral-500 dark:text-neutral-400">{breakdown}</span>
        )}
      </div>
      {total > 0 && (
        <div
          role="progressbar"
          aria-label={t('importHub.batch.progressLabel')}
          aria-valuemin={0}
          aria-valuemax={total}
          aria-valuenow={settled}
          aria-valuetext={progressText}
          className="h-1.5 rounded-full bg-neutral-200 dark:bg-neutral-700 overflow-hidden"
        >
          <div
            className="h-full rounded-full bg-accent-DEFAULT transition-all duration-300"
            style={{ width: `${percent}%` }}
          />
        </div>
      )}
    </div>
  )
}

export function BatchPanel({
  entries,
  onCancel,
  onClearFinished,
  onReset,
  onOpenActivity,
}: {
  entries: UploadBatchEntry[]
  /** Cancels one waiting file, or everything that still waits without an index. */
  onCancel: (index?: number) => void
  onClearFinished: () => void
  /** Omitted when another panel below owns the dismiss action. */
  onReset?: () => void
  onOpenActivity: (path: string) => void
}) {
  const { t } = useTranslation()
  const finished = summarizeBatch(entries).finished
  const clearable = finished && entries.some(isClearableEntry)
  return (
    <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-800/50 px-3 py-3 space-y-3">
      <BatchProgress entries={entries} />
      <BatchEntryList entries={entries} onCancelEntry={onCancel} onOpenActivity={onOpenActivity} />
      {entries.some(entry => entry.state === 'waiting') && (
        <button
          type="button"
          onClick={() => onCancel()}
          className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 text-xs font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors"
        >
          {t('importHub.batch.cancelAll')}
        </button>
      )}
      {(clearable || (finished && onReset)) && (
        <div className="flex flex-wrap gap-x-4 gap-y-1">
          {clearable && (
            <button
              type="button"
              onClick={onClearFinished}
              className="cursor-pointer text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
            >
              {t('importHub.batch.clearFinished')}
            </button>
          )}
          {finished && onReset && (
            <button
              onClick={onReset}
              className="cursor-pointer text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
            >
              {t('importHub.uploadMore')}
            </button>
          )}
        </div>
      )}
    </div>
  )
}
