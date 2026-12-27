import {
  useRef,
  useState,
  useEffect,
  useLayoutEffect,
  useCallback,
  type Dispatch,
  type FocusEvent,
  type RefObject,
  type SetStateAction,
} from 'react'
import type { TFunction } from 'i18next'
import { useTranslation } from 'react-i18next'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { useNavigate, Link } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { invalidateOpenPairs } from '@/lib/fusionCacheInvalidation'
import { Ban, X } from 'lucide-react'
import { importReasonLabel, importRequestReason } from '@/lib/importDiagnostics'
import { apiUpload } from '@/api/client'
import { getHotfolderSettings } from '@/api/settings'
import {
  fetchImportQueueCount,
  uploadMedia,
  type MediaUploadResult,
  type MediaUploadResultItem,
} from '@/api/importQueue'
import {
  cancelWaitingEntries,
  classifyUploadError,
  classifyUploadResponse,
  clearFinishedEntries,
  isClearableEntry,
  summarizeBatch,
  type UploadBatchEntry,
  type UploadEntryState,
  type UploadOutcome,
} from '@/lib/activityUploadBatch'

// ---------------------------------------------------------------------------
// Types
// ---------------------------------------------------------------------------

// The activity endpoint takes one file per request and answers synchronously, so
// the server queue only lists a file once its request has been accepted. The
// batch below is therefore tracked client-side: the full file list is known
// before the first request and every file keeps its own state until dismissed.
type UploadState =
  | { type: 'idle' }
  | { type: 'batch'; entries: UploadBatchEntry[]; run?: UploadBatchEntry[] }
  | ({ type: 'success'; count: number } & FinishedRun)
  | ({ type: 'media_success'; result: MediaUploadResult; activityEntries?: UploadBatchEntry[] } & FinishedRun)
  | ({ type: 'error'; message: string } & FinishedRun)

interface FinishedRun {
  /** Every file of the finished run, whichever panel shows it and whatever was cleared since. */
  run: UploadBatchEntry[]
}

// ---------------------------------------------------------------------------
// File type helpers
// ---------------------------------------------------------------------------

const ACTIVITY_REGEX = /\.(?:(?:fit|gpx|tcx)(?:\.gz)?|xml)$/i
const MEDIA_REGEX = /\.(jpe?g|png|gif|webp|avif|hei[cf]|jxl|tiff?|bmp|pdf)$/i
const DESKTOP_UPLOAD_ACCEPT_ATTR =
  '.fit,.gpx,.tcx,.fit.gz,.gpx.gz,.tcx.gz,.xml,.jpg,.jpeg,.png,.gif,.webp,.avif,.heic,.heif,.jxl,.tif,.tiff,.bmp,.pdf'

export function isIOSPlatform(
  nav: Pick<Navigator, 'userAgent' | 'platform' | 'maxTouchPoints'> | undefined = typeof navigator !== 'undefined'
    ? navigator
    : undefined,
): boolean {
  if (!nav) return false
  if (/iP(ad|hone|od)/i.test(nav.userAgent)) return true
  return nav.platform === 'MacIntel' && nav.maxTouchPoints > 1
}

// On iOS/iPadOS Safari, combining unregistered extensions (.fit/.tcx/.gpx) with
// concrete UTIs in accept= greys out activity files in the Files picker. Omit
// accept on iOS and rely on explicit client-side + server-side validation.
export function getImportHubAcceptAttr(
  nav: Pick<Navigator, 'userAgent' | 'platform' | 'maxTouchPoints'> | undefined = typeof navigator !== 'undefined'
    ? navigator
    : undefined,
): string | undefined {
  return isIOSPlatform(nav) ? undefined : DESKTOP_UPLOAD_ACCEPT_ATTR
}

function isActivityFile(f: File) {
  return ACTIVITY_REGEX.test(f.name)
}
function isMediaFile(f: File) {
  return MEDIA_REGEX.test(f.name)
}

// ---------------------------------------------------------------------------
// Inline SVG icons
// ---------------------------------------------------------------------------

function UploadIcon({ className }: { className?: string }) {
  return (
    <svg
      className={className}
      fill="none"
      viewBox="0 0 24 24"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M4 16v1a2 2 0 002 2h12a2 2 0 002-2v-1M12 12V4m0 0l-3.5 3.5M12 4l3.5 3.5" />
    </svg>
  )
}

function FileIcon({ className }: { className?: string }) {
  return (
    <svg
      className={className}
      fill="none"
      viewBox="0 0 24 24"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M14 2H6a2 2 0 00-2 2v16a2 2 0 002 2h12a2 2 0 002-2V8z" />
      <polyline points="14 2 14 8 20 8" />
    </svg>
  )
}

function FolderIcon({ className }: { className?: string }) {
  return (
    <svg
      className={className}
      fill="none"
      viewBox="0 0 24 24"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M22 19a2 2 0 01-2 2H4a2 2 0 01-2-2V5a2 2 0 012-2h5l2 3h9a2 2 0 012 2z" />
    </svg>
  )
}

function ChevronRightIcon({ className }: { className?: string }) {
  return (
    <svg
      className={className}
      fill="none"
      viewBox="0 0 24 24"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <polyline points="9 18 15 12 9 6" />
    </svg>
  )
}

function PencilIcon({ className }: { className?: string }) {
  return (
    <svg
      className={className}
      fill="none"
      viewBox="0 0 24 24"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M11 4H4a2 2 0 00-2 2v14a2 2 0 002 2h14a2 2 0 002-2v-7" />
      <path d="M18.5 2.5a2.121 2.121 0 013 3L12 15l-4 1 1-4 9.5-9.5z" />
    </svg>
  )
}

function SpinnerIcon({ className }: { className?: string }) {
  return (
    <svg className={className} fill="none" viewBox="0 0 24 24">
      <circle className="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" strokeWidth="4" />
      <path className="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8v8H4z" />
    </svg>
  )
}

function CheckIcon({ className }: { className?: string }) {
  return (
    <svg
      className={className}
      fill="none"
      viewBox="0 0 24 24"
      stroke="currentColor"
      strokeWidth="2.5"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M5 13l4 4L19 7" />
    </svg>
  )
}

// Simple "G" badge for Garmin
function GarminBadge() {
  return (
    <span className="inline-flex items-center justify-center w-5 h-5 rounded bg-[#007CC0] text-white text-[10px] font-bold shrink-0 select-none">
      G
    </span>
  )
}

// Simple "S" badge for Strava
function StravaBadge() {
  return (
    <span className="inline-flex items-center justify-center w-5 h-5 rounded bg-[#FC4C02] text-white text-[10px] font-bold shrink-0 select-none">
      S
    </span>
  )
}

// Simple "K" badge for Komoot
function KomootBadge() {
  return (
    <span className="inline-flex items-center justify-center w-5 h-5 rounded bg-[#6AA127] text-white text-[10px] font-bold shrink-0 select-none">
      K
    </span>
  )
}

// ---------------------------------------------------------------------------
// Upload helpers
// ---------------------------------------------------------------------------

async function uploadActivityFile(file: File, signal: AbortSignal): Promise<unknown> {
  const fd = new FormData()
  fd.append('file', file)
  // One key per file lets the client repeat the request once after a token
  // refresh without risking a second import.
  return apiUpload<unknown>('/activities/upload', fd, { idempotencyKey: crypto.randomUUID(), signal })
}

// ---------------------------------------------------------------------------
// Media results display
// ---------------------------------------------------------------------------

/** Registered import reason of a photo or document that was not accepted. */
function mediaFailureReason(item: MediaUploadResultItem | undefined): string {
  if (item?.status === 'storage_quota_exceeded') return 'storage quota exceeded'
  if (item?.status === 'skipped_limit_reached') return 'activity photo limit exceeded'
  return item?.error || 'processing failed'
}

function MediaResultItem({ item }: { item: MediaUploadResultItem }) {
  const { t } = useTranslation()
  if (item.status === 'assigned' && item.activity_id) {
    return (
      <div className="flex items-start gap-2 text-xs">
        <CheckIcon className="w-3.5 h-3.5 shrink-0 mt-0.5 text-green-500" />
        <span className="text-neutral-600 dark:text-neutral-300 truncate">
          <span className="font-medium">{item.filename}</span>
          {' → '}
          <Link to={`/activities/${item.activity_id}`} className="text-accent-DEFAULT hover:underline">
            {item.activity_title || t('importHub.openActivity')}
          </Link>
        </span>
      </div>
    )
  }
  if (item.status === 'queued') {
    return (
      <div className="flex items-start gap-2 text-xs">
        <span className="w-3.5 h-3.5 shrink-0 mt-0.5 rounded-full bg-orange-400 inline-block" />
        <span className="text-neutral-600 dark:text-neutral-300 truncate">
          <span className="font-medium">{item.filename}</span>
          {` – ${t('importHub.media.status.queued')}`}
        </span>
      </div>
    )
  }
  if (item.status === 'duplicate') {
    return (
      <div className="flex items-start gap-2 text-xs">
        <CheckIcon className="w-3.5 h-3.5 shrink-0 mt-0.5 text-neutral-400" />
        <span className="text-neutral-600 dark:text-neutral-300 truncate">
          <span className="font-medium">{item.filename}</span>
          {` – ${t('importHub.media.status.duplicate')}`}
        </span>
      </div>
    )
  }
  if (item.status === 'skipped_limit_reached') {
    return (
      <div className="flex items-start gap-2 text-xs">
        <span className="w-3.5 h-3.5 shrink-0 mt-0.5 rounded-full bg-amber-500 inline-block" />
        <span className="text-neutral-600 dark:text-neutral-300 truncate">
          <span className="font-medium">{item.filename}</span>
          {` – ${t('importHub.media.status.limitReached')}`}
        </span>
      </div>
    )
  }
  return (
    <div className="flex items-start gap-2 text-xs">
      <span className="w-3.5 h-3.5 shrink-0 mt-0.5 rounded-full bg-red-500 inline-block" />
      <span className="text-neutral-600 dark:text-neutral-300 truncate">
        <span className="font-medium">{item.filename}</span>
        {' – '}
        {importReasonLabel(mediaFailureReason(item), t)}
      </span>
    </div>
  )
}

function MediaSuccessPanel({
  result,
  onReset,
  onGoToQueue,
}: {
  result: MediaUploadResult
  onReset: () => void
  onGoToQueue: () => void
}) {
  const { t } = useTranslation()
  const assigned = result.results.filter(r => r.status === 'assigned')
  const queued = result.results.filter(r => r.status === 'queued')
  const duplicate = result.results.filter(r => r.status === 'duplicate')
  const skipped = result.results.filter(r => r.status === 'skipped_limit_reached')
  const failed = result.results.filter(r => r.status === 'storage_quota_exceeded' || r.status === 'error')

  return (
    <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-800/50 px-3 py-3 space-y-2">
      {assigned.length > 0 && (
        <div className="space-y-1">
          <p className="text-xs font-semibold text-green-700 dark:text-green-400">
            {t('importHub.media.assigned', { count: assigned.length })}
          </p>
          {assigned.map((item, i) => (
            <MediaResultItem key={i} item={item} />
          ))}
        </div>
      )}
      {queued.length > 0 && (
        <div className="space-y-1">
          <p className="text-xs font-semibold text-orange-600 dark:text-orange-400">
            {t('importHub.media.queued', { count: queued.length })}
          </p>
          {queued.slice(0, 3).map((item, i) => (
            <MediaResultItem key={i} item={item} />
          ))}
          {queued.length > 3 && (
            <p className="text-xs text-neutral-500">{t('importHub.media.more', { count: queued.length - 3 })}</p>
          )}
          <button onClick={onGoToQueue} className="cursor-pointer text-xs text-accent-DEFAULT hover:underline">
            {t('importHub.media.openQueue')}
          </button>
        </div>
      )}
      {duplicate.length > 0 && (
        <div className="space-y-1">
          <p className="text-xs font-semibold text-neutral-500 dark:text-neutral-400">
            {t('importHub.media.duplicates', { count: duplicate.length })}
          </p>
          {duplicate.slice(0, 3).map((item, i) => (
            <MediaResultItem key={i} item={item} />
          ))}
          {duplicate.length > 3 && (
            <p className="text-xs text-neutral-500">{t('importHub.media.more', { count: duplicate.length - 3 })}</p>
          )}
        </div>
      )}
      {skipped.length > 0 && (
        <div className="space-y-1">
          <p className="text-xs font-semibold text-amber-600 dark:text-amber-400">
            {t('importHub.media.skipped', { count: skipped.length })}
          </p>
          {skipped.slice(0, 3).map((item, i) => (
            <MediaResultItem key={i} item={item} />
          ))}
          {skipped.length > 3 && (
            <p className="text-xs text-neutral-500">{t('importHub.media.more', { count: skipped.length - 3 })}</p>
          )}
        </div>
      )}
      {failed.length > 0 && (
        <div className="space-y-1">
          <p className="text-xs font-semibold text-red-600 dark:text-red-400">
            {t('importHub.media.failed', { count: failed.length })}
          </p>
          {failed.slice(0, 3).map((item, i) => (
            <MediaResultItem key={i} item={item} />
          ))}
          {failed.length > 3 && (
            <p className="text-xs text-neutral-500">{t('importHub.media.more', { count: failed.length - 3 })}</p>
          )}
        </div>
      )}
      <button
        onClick={onReset}
        className="cursor-pointer text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
      >
        {t('importHub.uploadMore')}
      </button>
    </div>
  )
}

// ---------------------------------------------------------------------------
// Batch activity upload display
// ---------------------------------------------------------------------------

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
const CANCEL_ENTRY_ATTRIBUTE = 'data-cancel-entry'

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
function UploadAnnouncement({ state }: { state: UploadState }) {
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

function BatchPanel({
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

// ---------------------------------------------------------------------------
// Drag-and-drop zone
// ---------------------------------------------------------------------------

interface DropZoneProps {
  onFiles: (files: File[]) => void
  disabled: boolean
}

function DropZone({ onFiles, disabled }: DropZoneProps) {
  const { t } = useTranslation()
  const [dragging, setDragging] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)

  function handleDragOver(e: React.DragEvent) {
    e.preventDefault()
    if (!disabled) setDragging(true)
  }

  function handleDragLeave() {
    setDragging(false)
  }

  function handleDrop(e: React.DragEvent) {
    e.preventDefault()
    e.stopPropagation()
    setDragging(false)
    if (disabled) return
    const files = Array.from(e.dataTransfer.files)
    if (files.length > 0) onFiles(files)
  }

  function handleChange(e: React.ChangeEvent<HTMLInputElement>) {
    const files = Array.from(e.target.files ?? [])
    if (files.length > 0) onFiles(files)
    e.target.value = ''
  }

  const acceptAttr = getImportHubAcceptAttr()

  return (
    <button
      type="button"
      onClick={() => !disabled && inputRef.current?.click()}
      onDragOver={handleDragOver}
      onDragLeave={handleDragLeave}
      onDrop={handleDrop}
      disabled={disabled}
      className={`w-full rounded-lg border-2 border-dashed px-4 py-4 text-center transition-colors cursor-pointer focus:outline-none
        ${
          dragging
            ? 'border-accent-DEFAULT bg-accent-DEFAULT/10'
            : 'border-neutral-300 dark:border-neutral-700 hover:border-accent-DEFAULT hover:bg-neutral-50 dark:hover:bg-neutral-800/50'
        }
        ${disabled ? 'opacity-50 cursor-not-allowed' : ''}
      `}
    >
      <input ref={inputRef} type="file" accept={acceptAttr} multiple className="hidden" onChange={handleChange} />
      <UploadIcon className="w-5 h-5 mx-auto mb-1 text-neutral-400" />
      <p className="text-xs font-medium text-neutral-600 dark:text-neutral-300">{t('importHub.dropZone.formats')}</p>
      <p className="text-[11px] text-neutral-400 mt-0.5">{t('importHub.dropZone.hint')}</p>
    </button>
  )
}

// ---------------------------------------------------------------------------
// Shared upload handler hook (used by ImportUploadPanel and ImportHub)
// ---------------------------------------------------------------------------

// One serialized upload run. Drops and picks that arrive while it is active are
// appended to it and handled by the same loop, so requests never overlap.
interface RunEntry extends UploadBatchEntry {
  /** The file to send; missing for files rejected before the upload. */
  file?: File
  /** Photos and documents are sent together after the activity files. */
  isMedia: boolean
}

interface UploadRun {
  entries: RunEntry[]
  media: { attempted: boolean; succeeded: boolean; failure?: string; results: MediaUploadResultItem[] }
}

function createUploadRun(): UploadRun {
  return { entries: [], media: { attempted: false, succeeded: false, results: [] } }
}

function appendToRun(run: UploadRun, files: File[]) {
  const accepted = [...files.filter(isActivityFile), ...files.filter(isMediaFile)]
  const rejected = files.filter(f => !isActivityFile(f) && !isMediaFile(f))
  run.entries = [
    ...run.entries,
    ...accepted.map((file): RunEntry => ({ filename: file.name, state: 'waiting', file, isMedia: isMediaFile(file) })),
    ...rejected.map((file): RunEntry => ({ filename: file.name, state: 'unsupported', isMedia: false })),
  ]
}

/** What the list shows for a photo or document until its result panel replaces it. */
function classifyMediaResult(item: MediaUploadResultItem | undefined): UploadOutcome {
  switch (item?.status) {
    case 'assigned':
      return { state: 'imported', activityId: item.activity_id }
    // Waits in the import queue, no activity has it yet.
    case 'queued':
      return { state: 'processed' }
    case 'duplicate':
      return { state: 'duplicate' }
    default:
      return { state: 'failed', error: mediaFailureReason(item) }
  }
}

function useImportHubUpload(refetchQueueCount: () => unknown) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [uploadState, setUploadState] = useState<UploadState>({ type: 'idle' })
  const runRef = useRef<UploadRun | null>(null)
  const successTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  // The run state is local to this hook instance. Leaving the page aborts the
  // remaining requests instead of letting an invisible run continue (and a
  // remounted panel start a parallel one). The server finishes a file it has
  // already accepted, so an aborted in-flight file may still be imported.
  const abortRef = useRef<AbortController | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    abortRef.current = controller
    return () => {
      controller.abort()
      clearTimeout(successTimerRef.current)
    }
  }, [])

  const handleFiles = useCallback(
    async (files: File[]) => {
      if (files.length === 0) return

      const active = runRef.current
      if (active) {
        appendToRun(active, files)
        setUploadState({ type: 'batch', entries: active.entries })
        return
      }

      clearTimeout(successTimerRef.current)
      abortRef.current ??= new AbortController()
      const { signal } = abortRef.current
      const run = createUploadRun()
      appendToRun(run, files)
      runRef.current = run
      const update = (change: (entry: RunEntry, index: number) => RunEntry) => {
        run.entries = run.entries.map(change)
        setUploadState({ type: 'batch', entries: run.entries })
      }

      try {
        for (;;) {
          if (signal.aborted) return
          const index = run.entries.findIndex(entry => entry.state === 'waiting' && !entry.isMedia)
          const file = run.entries[index]?.file
          if (file) {
            const settle = (patch: Partial<UploadBatchEntry>) =>
              update((entry, i) => (i === index ? { ...entry, ...patch } : entry))
            settle({ state: 'processing' })
            try {
              const outcome = classifyUploadResponse(await uploadActivityFile(file, signal))
              if (signal.aborted) return
              settle(outcome)
            } catch (err) {
              if (signal.aborted) return
              settle(classifyUploadError(err))
            }
            continue
          }

          // Entries are only ever appended, so an index stays valid while the request runs.
          const waitingMedia = run.entries.flatMap((entry, i) =>
            entry.state === 'waiting' && entry.isMedia && entry.file ? [{ index: i, file: entry.file }] : [],
          )
          if (waitingMedia.length > 0) {
            const mediaFiles = waitingMedia.map(({ file: mediaFile }) => mediaFile)
            const positions = new Map(waitingMedia.map(({ index: entryIndex }, position) => [entryIndex, position]))
            run.media.attempted = true
            update((entry, i) => (positions.has(i) ? { ...entry, state: 'processing' } : entry))
            let results: MediaUploadResultItem[]
            try {
              results = (await uploadMedia(mediaFiles, signal)).results
              if (signal.aborted) return
              run.media.succeeded = true
              refetchQueueCount()
            } catch (err) {
              if (signal.aborted) return
              const msg = importRequestReason(err) ?? 'processing failed'
              run.media.failure = msg
              results = mediaFiles.map(
                (f): MediaUploadResultItem => ({ filename: f.name, status: 'error', error: msg }),
              )
            }
            run.media.results.push(...results)
            update((entry, i) => {
              const position = positions.get(i)
              return position === undefined ? entry : { ...entry, ...classifyMediaResult(results[position]) }
            })
            continue
          }
          break
        }

        // Nothing is left to send and no await separates this check from the
        // final state, so a later drop cannot slip in between.
        const { media } = run
        // The media panel lists what was sent.
        const entries = run.entries.filter(entry => !entry.isMedia || entry.state === 'cancelled')
        if (!media.attempted) {
          const only = entries[0]
          if (entries.length === 1 && !only.editsKept && (only.state === 'imported' || only.state === 'duplicate')) {
            setUploadState({ type: 'success', count: only.state === 'imported' ? 1 : 0, run: run.entries })
            successTimerRef.current = setTimeout(
              () => setUploadState(prev => (prev.type === 'success' ? { type: 'idle' } : prev)),
              4000,
            )
          } else {
            setUploadState({ type: 'batch', entries, run: run.entries })
          }
        } else if (!media.succeeded && entries.length === 0) {
          setUploadState({ type: 'error', message: importReasonLabel(media.failure, t), run: run.entries })
        } else {
          setUploadState({
            type: 'media_success',
            result: { results: media.results },
            activityEntries: entries.length > 0 ? entries : undefined,
            run: run.entries,
          })
        }
      } finally {
        if (run.entries.some(entry => entry.state === 'imported')) void invalidateOpenPairs(queryClient)
        runRef.current = null
      }
    },
    [refetchQueueCount, t, queryClient],
  )

  const cancelUploads = useCallback((index?: number) => {
    const run = runRef.current
    if (!run) return
    run.entries = cancelWaitingEntries(run.entries, index)
    setUploadState({ type: 'batch', entries: run.entries })
  }, [])

  return { uploadState, setUploadState, handleFiles, cancelUploads }
}

function clearFinished(state: UploadState): UploadState {
  if (state.type === 'batch') {
    const entries = clearFinishedEntries(state.entries)
    return entries.length > 0 ? { ...state, entries } : { type: 'idle' }
  }
  if (state.type === 'media_success' && state.activityEntries) {
    const entries = clearFinishedEntries(state.activityEntries)
    return { ...state, activityEntries: entries.length > 0 ? entries : undefined }
  }
  return state
}

// ---------------------------------------------------------------------------
// Upload state rendering (shared by ImportUploadPanel and ImportHub)
// ---------------------------------------------------------------------------

interface UploadStateActions {
  onFiles: (files: File[]) => void
  onCancel: (index?: number) => void
  onClearFinished: () => void
  onReset: () => void
  onNavigate: (path: string) => void
  onGoToQueue: () => void
}

/**
 * Keeps keyboard focus in the view when the focused control disappears, because
 * its action removed it or because the upload went on.
 */
function useFocusFallback(viewRef: RefObject<HTMLElement | null>, uploadState: UploadState) {
  const focusedRef = useRef<HTMLElement | null>(null)
  useLayoutEffect(() => {
    const lost = focusedRef.current
    if (!lost || lost.isConnected) return
    focusedRef.current = null
    if (document.activeElement && document.activeElement !== document.body) return
    const view = viewRef.current
    // After cancelling one file, focus goes to the next one that can be cancelled.
    // A file that started on its own must not hand its key press to another file.
    const index = Number(lost.getAttribute(CANCEL_ENTRY_ATTRIBUTE) ?? -1)
    const cancelled = uploadState.type === 'batch' && uploadState.entries[index]?.state === 'cancelled'
    const buttons = cancelled
      ? Array.from(view?.querySelectorAll<HTMLElement>(`[${CANCEL_ENTRY_ATTRIBUTE}]`) ?? [])
      : []
    const next = buttons.find(button => Number(button.getAttribute(CANCEL_ENTRY_ATTRIBUTE)) > index)
    ;(next ?? buttons.at(-1) ?? view)?.focus()
  })
  return {
    onFocus: (event: FocusEvent<HTMLElement>) => {
      focusedRef.current = event.target
    },
    onBlur: (event: FocusEvent<HTMLElement>) => {
      // Leaving the window blurs the control as well but keeps it active.
      if (document.activeElement !== event.target) focusedRef.current = null
    },
  }
}

function UploadStateView({
  setUploadState,
  ...props
}: {
  uploadState: UploadState
  setUploadState: Dispatch<SetStateAction<UploadState>>
} & Omit<UploadStateActions, 'onClearFinished' | 'onReset'>) {
  const viewRef = useRef<HTMLDivElement>(null)
  const focusHandlers = useFocusFallback(viewRef, props.uploadState)
  return (
    <div ref={viewRef} tabIndex={-1} className="focus:outline-none" {...focusHandlers}>
      <UploadAnnouncement state={props.uploadState} />
      <UploadStateContent
        {...props}
        onClearFinished={() => setUploadState(clearFinished)}
        onReset={() => setUploadState({ type: 'idle' })}
      />
    </div>
  )
}

function UploadStateContent({
  uploadState,
  onFiles,
  onCancel,
  onClearFinished,
  onReset,
  onNavigate,
  onGoToQueue,
}: { uploadState: UploadState } & UploadStateActions) {
  const { t } = useTranslation()
  const batchActions = { onCancel, onClearFinished, onOpenActivity: onNavigate }

  switch (uploadState.type) {
    case 'idle':
      return <DropZone onFiles={onFiles} disabled={false} />

    case 'batch':
      return (
        <div className="space-y-2">
          <BatchPanel entries={uploadState.entries} onReset={onReset} {...batchActions} />
          {/* While the batch runs, further picks and drops are appended to it. */}
          {!summarizeBatch(uploadState.entries).finished && <DropZone onFiles={onFiles} disabled={false} />}
        </div>
      )

    case 'success':
      return (
        <div className="flex items-center gap-2 rounded-lg border border-green-200 dark:border-green-800 bg-green-50 dark:bg-green-900/20 px-3 py-3 text-sm">
          <CheckIcon className="w-4 h-4 shrink-0 text-green-600 dark:text-green-400" />
          <span className="text-green-700 dark:text-green-300 font-medium">
            {uploadState.count === 0
              ? t('importHub.activityAlreadyExists')
              : t('importHub.activitiesImported', { count: uploadState.count })}
          </span>
          <button
            onClick={onReset}
            className="cursor-pointer ml-auto text-xs text-green-600 dark:text-green-400 hover:underline shrink-0"
          >
            {t('importHub.more')}
          </button>
        </div>
      )

    case 'media_success':
      return (
        <div className="space-y-2">
          {uploadState.activityEntries && <BatchPanel entries={uploadState.activityEntries} {...batchActions} />}
          <MediaSuccessPanel result={uploadState.result} onReset={onReset} onGoToQueue={onGoToQueue} />
        </div>
      )

    case 'error':
      return (
        <div className="space-y-2">
          <div className="rounded-lg border border-red-200 dark:border-red-800 bg-red-50 dark:bg-red-900/20 px-3 py-3 text-sm space-y-1.5">
            <p className="text-red-700 dark:text-red-300 font-medium line-clamp-2">{uploadState.message}</p>
            <button onClick={onReset} className="cursor-pointer text-xs text-red-600 dark:text-red-400 hover:underline">
              {t('importHub.retry')}
            </button>
          </div>
        </div>
      )
  }
}

// ---------------------------------------------------------------------------
// Reusable upload panel
// ---------------------------------------------------------------------------

interface ImportUploadPanelProps {
  onGoToQueue: () => void
  onNavigate: (path: string) => void
}

export function ImportUploadPanel({ onGoToQueue, onNavigate }: ImportUploadPanelProps) {
  const { refetch: refetchQueueCount } = useQuery({
    queryKey: ['import-queue-count'],
    queryFn: fetchImportQueueCount,
    enabled: false,
    retry: false,
  })

  const { uploadState, setUploadState, handleFiles, cancelUploads } = useImportHubUpload(refetchQueueCount)

  return (
    <div className="space-y-2">
      <UploadStateView
        uploadState={uploadState}
        setUploadState={setUploadState}
        onFiles={handleFiles}
        onCancel={cancelUploads}
        onNavigate={onNavigate}
        onGoToQueue={onGoToQueue}
      />
    </div>
  )
}

// ---------------------------------------------------------------------------
// Main ImportHub component
// ---------------------------------------------------------------------------

export default function ImportHub() {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const [open, setOpen] = useState(false)
  const containerRef = useRef<HTMLDivElement>(null)

  // Queue count badge
  const { data: queueCount = 0, refetch: refetchQueueCount } = useQuery({
    queryKey: ['import-queue-count'],
    queryFn: fetchImportQueueCount,
    staleTime: 60_000,
    retry: false,
  })

  const { uploadState, setUploadState, handleFiles, cancelUploads } = useImportHubUpload(refetchQueueCount)

  const hotfolder = useQuery({
    queryKey: ['hotfolder-settings'],
    queryFn: getHotfolderSettings,
    enabled: open,
    retry: false,
  })
  const hotfolderEnabled = hotfolder.isPending ? null : !!hotfolder.data?.hotfolder_active

  // Close on click outside
  useEffect(() => {
    if (!open) return
    function onPointerDown(e: PointerEvent) {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setOpen(false)
      }
    }
    document.addEventListener('pointerdown', onPointerDown)
    return () => document.removeEventListener('pointerdown', onPointerDown)
  }, [open])

  useEscapeKey(() => setOpen(false), open)

  // Global drag & drop — opens the popover when files are dragged anywhere on the page
  useEffect(() => {
    const handleWindowDragOver = (e: DragEvent) => {
      if (e.dataTransfer?.types.includes('Files')) {
        e.preventDefault()
        e.stopPropagation()
        setOpen(true)
      }
    }

    const handleWindowDrop = (e: DragEvent) => {
      e.preventDefault()
      e.stopPropagation()
      const files = Array.from(e.dataTransfer?.files ?? [])
      if (files.length > 0) {
        setOpen(true)
        handleFiles(files)
      }
    }

    window.addEventListener('dragover', handleWindowDragOver)
    window.addEventListener('drop', handleWindowDrop)
    return () => {
      window.removeEventListener('dragover', handleWindowDragOver)
      window.removeEventListener('drop', handleWindowDrop)
    }
  }, [handleFiles])

  function handleImporterLink(tab: 'garmin' | 'strava' | 'komoot') {
    setOpen(false)
    navigate(`/imports?source=${tab}`)
  }

  function handleGoToQueue() {
    setOpen(false)
    navigate('/imports?view=review')
  }

  function handleNavigateAndClose(path: string) {
    setOpen(false)
    navigate(path)
  }

  return (
    <div ref={containerRef} className="relative">
      {/* Trigger button */}
      <button
        onClick={() => setOpen(v => !v)}
        aria-label={t('importHub.openHub')}
        className={`cursor-pointer relative flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-sm font-medium transition-colors
          ${
            open
              ? 'bg-accent-DEFAULT text-white'
              : 'text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800'
          }`}
      >
        <UploadIcon className="w-4 h-4 shrink-0" />
        <span className="hidden sm:inline">{t('importHub.upload')}</span>
        {queueCount > 0 && (
          <span className="absolute -top-1 -right-1 flex items-center justify-center w-4 h-4 rounded-full bg-orange-500 text-white text-[10px] font-bold leading-none">
            {queueCount > 9 ? '9+' : queueCount}
          </span>
        )}
      </button>

      {/* Popover */}
      {open && (
        <div
          className="absolute right-0 top-full mt-2 w-80 rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 shadow-xl z-50 overflow-hidden"
          role="dialog"
          aria-label={t('importHub.dialogLabel')}
        >
          {/* Header */}
          <div className="px-4 pt-3 pb-2 border-b border-neutral-100 dark:border-neutral-800 flex items-center justify-between">
            <h2 className="text-sm font-semibold text-neutral-900 dark:text-neutral-100">{t('importHub.upload')}</h2>
            {queueCount > 0 && (
              <button
                onClick={handleGoToQueue}
                className="cursor-pointer flex items-center gap-1 text-xs text-orange-600 dark:text-orange-400 hover:underline"
              >
                <span className="w-1.5 h-1.5 rounded-full bg-orange-500 inline-block" />
                {t('importHub.toReview', { count: queueCount })}
              </button>
            )}
          </div>

          <div className="p-4 space-y-4">
            {/* Section 1: Direct file upload */}
            <div className="space-y-2">
              <div className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-neutral-400 dark:text-neutral-500">
                <FileIcon className="w-3.5 h-3.5" />
                {t('importHub.uploadFile')}
              </div>

              <UploadStateView
                uploadState={uploadState}
                setUploadState={setUploadState}
                onFiles={handleFiles}
                onCancel={cancelUploads}
                onNavigate={handleNavigateAndClose}
                onGoToQueue={handleGoToQueue}
              />
            </div>

            {/* Divider */}
            <div className="h-px bg-neutral-100 dark:bg-neutral-800" />

            {/* Section: Manual activity */}
            <div className="space-y-2">
              <div className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-neutral-400 dark:text-neutral-500">
                <PencilIcon className="w-3.5 h-3.5" />
                {t('importHub.manualActivity')}
              </div>

              <button
                onClick={() => {
                  setOpen(false)
                  navigate('/activities/manual')
                }}
                className="cursor-pointer w-full flex items-center gap-3 rounded-lg px-3 py-2.5 text-sm text-left text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors group"
              >
                <PencilIcon className="w-5 h-5 shrink-0 text-neutral-400 group-hover:text-neutral-600 dark:group-hover:text-neutral-200 transition-colors" />
                <span className="flex-1 font-medium">{t('importHub.createManualActivity')}</span>
                <ChevronRightIcon className="w-3.5 h-3.5 text-neutral-400 group-hover:text-neutral-600 dark:group-hover:text-neutral-200 transition-colors" />
              </button>
            </div>

            {/* Divider */}
            <div className="h-px bg-neutral-100 dark:bg-neutral-800" />

            {/* Section 2: Importer links */}
            <div className="space-y-2">
              <div className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-neutral-400 dark:text-neutral-500">
                <svg className="w-3.5 h-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth="2">
                  <path
                    strokeLinecap="round"
                    strokeLinejoin="round"
                    d="M4 16v1a2 2 0 002 2h12a2 2 0 002-2v-1M8 12l4-4 4 4M12 8v8"
                  />
                </svg>
                {t('importHub.bulkImporter')}
              </div>

              <button
                onClick={() => handleImporterLink('garmin')}
                className="cursor-pointer w-full flex items-center gap-3 rounded-lg px-3 py-2.5 text-sm text-left text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors group"
              >
                <GarminBadge />
                <span className="flex-1 font-medium">Garmin Connect</span>
                <ChevronRightIcon className="w-3.5 h-3.5 text-neutral-400 group-hover:text-neutral-600 dark:group-hover:text-neutral-200 transition-colors" />
              </button>

              <button
                onClick={() => handleImporterLink('strava')}
                className="cursor-pointer w-full flex items-center gap-3 rounded-lg px-3 py-2.5 text-sm text-left text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors group"
              >
                <StravaBadge />
                <span className="flex-1 font-medium">Strava</span>
                <ChevronRightIcon className="w-3.5 h-3.5 text-neutral-400 group-hover:text-neutral-600 dark:group-hover:text-neutral-200 transition-colors" />
              </button>

              <button
                onClick={() => handleImporterLink('komoot')}
                className="cursor-pointer w-full flex items-center gap-3 rounded-lg px-3 py-2.5 text-sm text-left text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors group"
              >
                <KomootBadge />
                <span className="flex-1 font-medium">Komoot</span>
                <ChevronRightIcon className="w-3.5 h-3.5 text-neutral-400 group-hover:text-neutral-600 dark:group-hover:text-neutral-200 transition-colors" />
              </button>
            </div>

            {/* Divider */}
            <div className="h-px bg-neutral-100 dark:bg-neutral-800" />

            {/* Section 3: Hotfolder status */}
            <div className="space-y-2">
              <div className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-neutral-400 dark:text-neutral-500">
                <FolderIcon className="w-3.5 h-3.5" />
                {t('importHub.hotfolderLabel')}
              </div>

              <button
                onClick={() => {
                  setOpen(false)
                  navigate('/settings')
                }}
                className="cursor-pointer w-full flex items-center gap-3 rounded-lg px-3 py-2.5 text-sm text-left text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors group"
              >
                <span className="shrink-0">
                  {hotfolderEnabled === null ? (
                    <span className="w-2 h-2 rounded-full bg-neutral-300 dark:bg-neutral-600 inline-block" />
                  ) : hotfolderEnabled ? (
                    <span className="w-2 h-2 rounded-full bg-emerald-500 inline-block" />
                  ) : (
                    <span className="w-2 h-2 rounded-full bg-neutral-400 dark:bg-neutral-600 inline-block" />
                  )}
                </span>
                <span className="flex-1">
                  {hotfolderEnabled === null
                    ? t('importHub.loading')
                    : hotfolderEnabled
                      ? t('importHub.hotfolderActive')
                      : t('importHub.hotfolderInactive')}
                </span>
                <ChevronRightIcon className="w-3.5 h-3.5 text-neutral-400 group-hover:text-neutral-600 dark:group-hover:text-neutral-200 transition-colors" />
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
