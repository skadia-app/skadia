import type { TFunction } from 'i18next'
import { apiUpload } from '@/api/client'
import { uploadMedia, type MediaUploadResultItem } from '@/api/importQueue'
import {
  classifyUploadError,
  classifyUploadResponse,
  type UploadBatchEntry,
  type UploadOutcome,
} from '@/lib/activityUploadBatch'
import { importReasonLabel, importRequestReason } from '@/lib/importDiagnostics'
import { isActivityFile, isMediaFile } from './files'
import type { UploadState } from './uploadState'
import { newUuid } from '@/lib/uuid'

async function uploadActivityFile(file: File, signal: AbortSignal): Promise<unknown> {
  const fd = new FormData()
  fd.append('file', file)
  // One key per file lets the client repeat the request once after a token
  // refresh without risking a second import.
  return apiUpload<unknown>('/activities/upload', fd, { idempotencyKey: newUuid(), signal })
}

/** Registered import reason of a photo or document that was not accepted. */
export function mediaFailureReason(item: MediaUploadResultItem | undefined): string {
  if (item?.status === 'storage_quota_exceeded') return 'storage quota exceeded'
  if (item?.status === 'skipped_limit_reached') return 'activity photo limit exceeded'
  return item?.error || 'processing failed'
}

// One serialized upload run. Drops and picks that arrive while it is active are
// appended to it and handled by the same loop, so requests never overlap.
export interface RunEntry extends UploadBatchEntry {
  /** The file to send; missing for files rejected before the upload. */
  file?: File
  /** Photos and documents are sent together after the activity files. */
  isMedia: boolean
}

export interface UploadRun {
  entries: RunEntry[]
  media: { attempted: boolean; succeeded: boolean; failure?: string; results: MediaUploadResultItem[] }
}

export function createUploadRun(): UploadRun {
  return { entries: [], media: { attempted: false, succeeded: false, results: [] } }
}

export function appendToRun(run: UploadRun, files: File[]) {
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

type UpdateRun = (change: (entry: RunEntry, index: number) => RunEntry) => void

async function processActivityFile(file: File, index: number, signal: AbortSignal, update: UpdateRun) {
  const settle = (patch: Partial<UploadBatchEntry>) =>
    update((entry, i) => (i === index ? { ...entry, ...patch } : entry))
  settle({ state: 'processing' })
  try {
    const outcome = classifyUploadResponse(await uploadActivityFile(file, signal))
    if (!signal.aborted) settle(outcome)
  } catch (err) {
    if (!signal.aborted) settle(classifyUploadError(err))
  }
}

function waitingMediaFiles(run: UploadRun) {
  return run.entries.flatMap((entry, i) =>
    entry.state === 'waiting' && entry.isMedia && entry.file ? [{ index: i, file: entry.file }] : [],
  )
}

async function processMediaFiles(
  run: UploadRun,
  waiting: ReturnType<typeof waitingMediaFiles>,
  signal: AbortSignal,
  update: UpdateRun,
  refetchQueueCount: () => unknown,
) {
  const files = waiting.map(({ file }) => file)
  // Entries are only appended, so positions stay valid while the request runs.
  const positions = new Map(waiting.map(({ index }, position) => [index, position]))
  run.media.attempted = true
  update((entry, i) => (positions.has(i) ? { ...entry, state: 'processing' } : entry))
  let results: MediaUploadResultItem[]
  try {
    results = (await uploadMedia(files, signal)).results
    if (signal.aborted) return
    run.media.succeeded = true
    refetchQueueCount()
  } catch (err) {
    if (signal.aborted) return
    const message = importRequestReason(err) ?? 'processing failed'
    run.media.failure = message
    results = files.map(file => ({ filename: file.name, status: 'error', error: message }))
  }
  run.media.results.push(...results)
  update((entry, i) => {
    const position = positions.get(i)
    return position === undefined ? entry : { ...entry, ...classifyMediaResult(results[position]) }
  })
}

/** Starts one request, or returns synchronously when the run has no work left. */
export function processNextUpload(
  run: UploadRun,
  signal: AbortSignal,
  update: UpdateRun,
  refetchQueueCount: () => unknown,
) {
  const index = run.entries.findIndex(entry => entry.state === 'waiting' && !entry.isMedia)
  const file = run.entries[index]?.file
  if (file) return processActivityFile(file, index, signal, update)
  const waiting = waitingMediaFiles(run)
  if (waiting.length > 0) return processMediaFiles(run, waiting, signal, update, refetchQueueCount)
}

export function finishedUploadState(run: UploadRun, t: TFunction): UploadState {
  const { media } = run
  // The media panel lists what was sent; cancelled photos stay in the batch list.
  const entries = run.entries.filter(entry => !entry.isMedia || entry.state === 'cancelled')
  if (!media.attempted) {
    const only = entries[0]
    if (entries.length === 1 && !only.editsKept && (only.state === 'imported' || only.state === 'duplicate')) {
      return { type: 'success', count: only.state === 'imported' ? 1 : 0, run: run.entries }
    }
    return { type: 'batch', entries, run: run.entries }
  }
  if (!media.succeeded && entries.length === 0) {
    return { type: 'error', message: importReasonLabel(media.failure, t), run: run.entries }
  }
  return {
    type: 'media_success',
    result: { results: media.results },
    activityEntries: entries.length > 0 ? entries : undefined,
    run: run.entries,
  }
}
