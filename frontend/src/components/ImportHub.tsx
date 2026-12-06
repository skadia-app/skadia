import { useRef, useState, useEffect, useCallback, type Dispatch, type SetStateAction } from 'react'
import { useTranslation } from 'react-i18next'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { useNavigate, Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { apiUpload } from '@/api/client'
import { getShadowFSSettings } from '@/api/settings'
import { fetchImportQueueCount, type MediaUploadResult, type MediaUploadResultItem } from '@/api/importQueue'
import {
  classifyUploadError,
  classifyUploadResponse,
  summarizeBatch,
  type UploadBatchEntry,
  type UploadEntryState,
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
  // Media request in flight. `activityEntries` carries the outcomes of activity
  // files from the same drop so they stay visible.
  | { type: 'uploading'; filename: string; activityEntries?: UploadBatchEntry[] }
  | { type: 'batch'; entries: UploadBatchEntry[] }
  | { type: 'success'; count: number }
  | { type: 'media_success'; result: MediaUploadResult; activityEntries?: UploadBatchEntry[] }
  | { type: 'error'; message: string; activityEntries?: UploadBatchEntry[] }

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

async function uploadMediaFiles(files: File[], signal: AbortSignal): Promise<MediaUploadResult> {
  const fd = new FormData()
  for (const f of files) fd.append('files', f)
  return apiUpload<MediaUploadResult>('/upload/media', fd, { signal })
}

// ---------------------------------------------------------------------------
// Media results display
// ---------------------------------------------------------------------------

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
            {item.activity_title ?? item.activity_id}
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
        {item.error ?? t('importHub.media.status.error')}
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
  }
}

function BatchEntryList({
  entries,
  onOpenActivity,
}: {
  entries: UploadBatchEntry[]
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
  }

  return (
    <ul ref={listRef} className="space-y-1.5 max-h-52 overflow-y-auto">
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
            {(entry.error || entry.httpStatus !== undefined) && (
              <span className="block text-red-600 dark:text-red-400 break-words line-clamp-3" title={entry.error}>
                {entry.error ?? t('importHub.batch.errorHttp', { status: entry.httpStatus })}
              </span>
            )}
          </span>
        </li>
      ))}
    </ul>
  )
}

function BatchProgress({ entries }: { entries: UploadBatchEntry[] }) {
  const { t } = useTranslation()
  const summary = summarizeBatch(entries)
  const progressText = t('importHub.batch.progress', { completed: summary.settled, count: summary.total })
  const breakdown = [
    summary.imported > 0 && t('importHub.batch.summary.imported', { count: summary.imported }),
    summary.updated > 0 && t('importHub.batch.summary.updated', { count: summary.updated }),
    summary.processed > 0 && t('importHub.batch.summary.processed', { count: summary.processed }),
    summary.duplicate > 0 && t('importHub.batch.summary.duplicate', { count: summary.duplicate }),
    summary.unsupported > 0 && t('importHub.batch.summary.unsupported', { count: summary.unsupported }),
    summary.failed > 0 && t('importHub.batch.summary.failed', { count: summary.failed }),
  ]
    .filter(Boolean)
    .join(' · ')
  const percent = summary.total > 0 ? Math.round((summary.settled / summary.total) * 100) : 0

  const finishedText = t('importHub.batch.finished', { count: summary.total })
  const details = [finishedText, breakdown].filter(Boolean).join(' · ')

  return (
    <div className="space-y-1.5">
      {/* Visual counter only; the progressbar below exposes the value to assistive technology. */}
      <div aria-hidden="true" className="text-xs font-medium text-neutral-700 dark:text-neutral-200">
        <span className="block">{summary.finished ? finishedText : progressText}</span>
        {summary.finished && breakdown && (
          <span className="block font-normal text-neutral-500 dark:text-neutral-400">{breakdown}</span>
        )}
      </div>
      {/* The only live region: changes when the batch size changes and once when it ends, not per file. */}
      <div role="status" aria-live="polite" className="sr-only">
        {summary.finished
          ? t('importHub.batch.announce.finished', { details })
          : t('importHub.batch.announce.running', { count: summary.total })}
      </div>
      <div
        role="progressbar"
        aria-label={t('importHub.batch.progressLabel')}
        aria-valuemin={0}
        aria-valuemax={summary.total}
        aria-valuenow={summary.settled}
        aria-valuetext={progressText}
        className="h-1.5 rounded-full bg-neutral-200 dark:bg-neutral-700 overflow-hidden"
      >
        <div
          className="h-full rounded-full bg-accent-DEFAULT transition-all duration-300"
          style={{ width: `${percent}%` }}
        />
      </div>
    </div>
  )
}

function BatchPanel({
  entries,
  onReset,
  onOpenActivity,
}: {
  entries: UploadBatchEntry[]
  /** Omitted when another panel below owns the dismiss action. */
  onReset?: () => void
  onOpenActivity: (path: string) => void
}) {
  const { t } = useTranslation()
  const finished = summarizeBatch(entries).finished
  return (
    <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-800/50 px-3 py-3 space-y-3">
      <BatchProgress entries={entries} />
      <BatchEntryList entries={entries} onOpenActivity={onOpenActivity} />
      {finished && onReset && (
        <button
          onClick={onReset}
          className="cursor-pointer text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
        >
          {t('importHub.uploadMore')}
        </button>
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
interface UploadRun {
  entries: UploadBatchEntry[]
  // Parallel to `entries`: the file still to send (undefined for rejected files).
  files: Array<File | undefined>
  pendingMedia: File[]
  phase: 'activity' | 'media'
  mediaLabel: string
  media: { attempted: boolean; succeeded: boolean; failure?: string; results: MediaUploadResultItem[] }
}

function createUploadRun(): UploadRun {
  return {
    entries: [],
    files: [],
    pendingMedia: [],
    phase: 'activity',
    mediaLabel: '',
    media: { attempted: false, succeeded: false, results: [] },
  }
}

function appendToRun(run: UploadRun, files: File[]) {
  const activityFiles = files.filter(isActivityFile)
  const rejectedFiles = files.filter(f => !isActivityFile(f) && !isMediaFile(f))
  run.entries = [
    ...run.entries,
    ...activityFiles.map((file): UploadBatchEntry => ({ filename: file.name, state: 'waiting' })),
    ...rejectedFiles.map((file): UploadBatchEntry => ({ filename: file.name, state: 'unsupported' })),
  ]
  run.files = [...run.files, ...activityFiles, ...rejectedFiles.map(() => undefined)]
  run.pendingMedia.push(...files.filter(isMediaFile))
}

function publishRun(run: UploadRun, setUploadState: Dispatch<SetStateAction<UploadState>>) {
  setUploadState(
    run.phase === 'media'
      ? {
          type: 'uploading',
          filename: run.mediaLabel,
          activityEntries: run.entries.length > 0 ? run.entries : undefined,
        }
      : { type: 'batch', entries: run.entries },
  )
}

function useImportHubUpload(refetchQueueCount: () => unknown) {
  const { t } = useTranslation()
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
        publishRun(active, setUploadState)
        return
      }

      const hasActivity = files.some(isActivityFile)
      const hasMedia = files.some(isMediaFile)
      if (!hasActivity && !hasMedia) {
        const unsupportedFiles = files
        const shownNames = unsupportedFiles
          .slice(0, 3)
          .map(f => f.name)
          .join(', ')
        const suffix = unsupportedFiles.length > 3 ? '…' : ''
        setUploadState({
          type: 'error',
          message: t('importHub.unsupportedFile', {
            count: unsupportedFiles.length,
            names: shownNames + suffix,
          }),
        })
        return
      }

      clearTimeout(successTimerRef.current)
      abortRef.current ??= new AbortController()
      const { signal } = abortRef.current
      const run = createUploadRun()
      appendToRun(run, files)
      runRef.current = run
      const publish = () => publishRun(run, setUploadState)

      try {
        for (;;) {
          if (signal.aborted) return
          const index = run.entries.findIndex(entry => entry.state === 'waiting')
          const file = index >= 0 ? run.files[index] : undefined
          if (file) {
            const settle = (patch: Partial<UploadBatchEntry>) => {
              run.entries = run.entries.map((entry, i) => (i === index ? { ...entry, ...patch } : entry))
              publish()
            }
            run.phase = 'activity'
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

          if (run.pendingMedia.length > 0) {
            const mediaFiles = run.pendingMedia.splice(0)
            run.phase = 'media'
            run.mediaLabel =
              mediaFiles.length === 1 ? mediaFiles[0].name : t('importHub.fileCount', { count: mediaFiles.length })
            run.media.attempted = true
            publish()
            try {
              const result = await uploadMediaFiles(mediaFiles, signal)
              if (signal.aborted) return
              run.media.results.push(...result.results)
              run.media.succeeded = true
              refetchQueueCount()
            } catch (err) {
              if (signal.aborted) return
              const msg = err instanceof Error ? err.message : String(err)
              run.media.failure = msg
              run.media.results.push(
                ...mediaFiles.map((f): MediaUploadResultItem => ({ filename: f.name, status: 'error', error: msg })),
              )
            }
            run.phase = 'activity'
            continue
          }
          break
        }

        // Nothing is left to send and no await separates this check from the
        // final state, so a later drop cannot slip in between.
        const { entries, media } = run
        if (!media.attempted) {
          const only = entries[0]
          if (entries.length === 1 && (only.state === 'imported' || only.state === 'duplicate')) {
            setUploadState({ type: 'success', count: only.state === 'imported' ? 1 : 0 })
            successTimerRef.current = setTimeout(
              () => setUploadState(prev => (prev.type === 'success' ? { type: 'idle' } : prev)),
              4000,
            )
          } else {
            publish()
          }
        } else if (!media.succeeded && entries.length === 0) {
          setUploadState({ type: 'error', message: media.failure ?? '' })
        } else {
          setUploadState({
            type: 'media_success',
            result: { results: media.results },
            activityEntries: entries.length > 0 ? entries : undefined,
          })
        }
      } finally {
        runRef.current = null
      }
    },
    [refetchQueueCount, t],
  )

  return { uploadState, setUploadState, handleFiles }
}

// ---------------------------------------------------------------------------
// Upload state rendering (shared by ImportUploadPanel and ImportHub)
// ---------------------------------------------------------------------------

function UploadStateView({
  uploadState,
  setUploadState,
  onFiles,
  onNavigate,
  onGoToQueue,
}: {
  uploadState: UploadState
  setUploadState: Dispatch<SetStateAction<UploadState>>
  onFiles: (files: File[]) => void
  onNavigate: (path: string) => void
  onGoToQueue: () => void
}) {
  const { t } = useTranslation()
  const reset = () => setUploadState({ type: 'idle' })

  switch (uploadState.type) {
    case 'idle':
      return <DropZone onFiles={onFiles} disabled={false} />

    case 'batch':
      return (
        <div className="space-y-2">
          <BatchPanel entries={uploadState.entries} onReset={reset} onOpenActivity={onNavigate} />
          {/* While the batch runs, further picks and drops are appended to it. */}
          {!summarizeBatch(uploadState.entries).finished && <DropZone onFiles={onFiles} disabled={false} />}
        </div>
      )

    case 'uploading':
      return (
        <div className="space-y-2">
          {uploadState.activityEntries && (
            <BatchPanel entries={uploadState.activityEntries} onOpenActivity={onNavigate} />
          )}
          <div className="flex items-center gap-2 rounded-lg border border-neutral-200 dark:border-neutral-800 px-3 py-3 text-sm text-neutral-600 dark:text-neutral-300">
            <SpinnerIcon className="w-4 h-4 animate-spin shrink-0 text-accent-DEFAULT" />
            <span className="truncate">{uploadState.filename}</span>
          </div>
          <DropZone onFiles={onFiles} disabled={false} />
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
            onClick={reset}
            className="cursor-pointer ml-auto text-xs text-green-600 dark:text-green-400 hover:underline shrink-0"
          >
            {t('importHub.more')}
          </button>
        </div>
      )

    case 'media_success':
      return (
        <div className="space-y-2">
          {uploadState.activityEntries && (
            <BatchPanel entries={uploadState.activityEntries} onOpenActivity={onNavigate} />
          )}
          <MediaSuccessPanel result={uploadState.result} onReset={reset} onGoToQueue={onGoToQueue} />
        </div>
      )

    case 'error':
      return (
        <div className="space-y-2">
          {uploadState.activityEntries && (
            <BatchPanel entries={uploadState.activityEntries} onOpenActivity={onNavigate} />
          )}
          <div className="rounded-lg border border-red-200 dark:border-red-800 bg-red-50 dark:bg-red-900/20 px-3 py-3 text-sm space-y-1.5">
            <p className="text-red-700 dark:text-red-300 font-medium line-clamp-2">{uploadState.message}</p>
            <button onClick={reset} className="cursor-pointer text-xs text-red-600 dark:text-red-400 hover:underline">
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

  const { uploadState, setUploadState, handleFiles } = useImportHubUpload(refetchQueueCount)

  return (
    <div className="space-y-2">
      <UploadStateView
        uploadState={uploadState}
        setUploadState={setUploadState}
        onFiles={handleFiles}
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
  const [hotfolderEnabled, setHotfolderEnabled] = useState<boolean | null>(null)
  const containerRef = useRef<HTMLDivElement>(null)

  // Queue count badge
  const { data: queueCount = 0, refetch: refetchQueueCount } = useQuery({
    queryKey: ['import-queue-count'],
    queryFn: fetchImportQueueCount,
    staleTime: 60_000,
    retry: false,
  })

  const { uploadState, setUploadState, handleFiles } = useImportHubUpload(refetchQueueCount)

  // Load hotfolder status when popover opens
  useEffect(() => {
    if (open && hotfolderEnabled === null) {
      getShadowFSSettings()
        .then(s => setHotfolderEnabled(s?.hotfolder_enabled ?? false))
        .catch(() => setHotfolderEnabled(false))
    }
  }, [open, hotfolderEnabled])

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
