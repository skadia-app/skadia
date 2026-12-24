import { ApiError } from '@/api/client'
import { importRequestReason } from './importDiagnostics'

export type UploadEntryState =
  | 'waiting'
  | 'processing'
  | 'imported'
  // Existing activity was enriched or replaced by the file.
  | 'updated'
  // Accepted as health or monitoring data; no activity was created.
  | 'processed'
  | 'duplicate'
  | 'unsupported'
  | 'failed'
  // Taken out of the batch before it was sent.
  | 'cancelled'

export interface UploadBatchEntry {
  filename: string
  state: UploadEntryState
  /** Activity created, updated, or matched as duplicate by the server. */
  activityId?: string
  /** The activity is trimmed or split, so the file did not replace its recording. */
  editsKept?: boolean
  /** Registered import reason, set for `failed` entries only. */
  error?: string
  /** HTTP status of a `failed` entry whose response carried no usable reason. */
  httpStatus?: number
}

export type UploadOutcome = Pick<UploadBatchEntry, 'state' | 'activityId' | 'editsKept' | 'error' | 'httpStatus'>

export interface UploadBatchSummary {
  total: number
  /** Entries that reached a final state (anything but waiting/processing). */
  settled: number
  imported: number
  updated: number
  processed: number
  duplicate: number
  unsupported: number
  failed: number
  cancelled: number
  finished: boolean
}

const SETTLED_STATES: ReadonlySet<UploadEntryState> = new Set([
  'imported',
  'updated',
  'processed',
  'duplicate',
  'unsupported',
  'failed',
  'cancelled',
])

// Files that need attention stay listed until the whole list is dismissed.
const CLEARABLE_STATES: ReadonlySet<UploadEntryState> = new Set([
  'imported',
  'updated',
  'processed',
  'duplicate',
  'cancelled',
])

// Older servers append the filename to the unsupported format cause.
// Only use the prefix to identify the outcome, never to display the detail.
const UNSUPPORTED_DETAIL_PREFIX = 'unsupported or unreadable file: unsupported format'

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined
}

function stringField(record: Record<string, unknown> | undefined, key: string): string | undefined {
  const value = record?.[key]
  return typeof value === 'string' && value !== '' ? value : undefined
}

/**
 * Maps a successful (2xx) `POST /activities/upload` body to a per-file outcome.
 *
 * Response shapes written by the handler:
 *  - `{status: 'duplicate', activity_id}`: file already imported
 *  - `{status: 'enriched' | 'replaced', activity_id}`: existing activity updated
 *    (both with `edits_kept` if it is trimmed or split and kept its recording)
 *  - `{status: 'completed', data_type: 'non_activity', fit_type, skip_reason?}`: monitoring FIT, no activity
 *  - `{activity: {id, ...}, warnings?}`: new single-session activity
 *  - activity object (`id`) or `{parent_id}`: new multisport activity
 */
export function classifyUploadResponse(response: unknown): UploadOutcome {
  const body = asRecord(response)
  const kept = body?.edits_kept === true ? { editsKept: true } : {}
  if (stringField(body, 'status') === 'duplicate') {
    return { state: 'duplicate', activityId: stringField(body, 'activity_id'), ...kept }
  }
  const status = stringField(body, 'status')
  if (status === 'completed' && stringField(body, 'data_type') === 'non_activity') {
    return { state: stringField(body, 'skip_reason') === 'duplicate' ? 'duplicate' : 'processed' }
  }
  if (status === 'enriched' || status === 'replaced') {
    return { state: 'updated', activityId: stringField(body, 'activity_id'), ...kept }
  }
  const activityId =
    stringField(body, 'activity_id') ??
    stringField(asRecord(body?.activity), 'id') ??
    stringField(body, 'parent_id') ??
    stringField(body, 'id')
  return { state: 'imported', activityId }
}

export function classifyUploadError(err: unknown): UploadOutcome {
  const reason = importRequestReason(err)
  if (reason === 'unsupported format') return { state: 'unsupported' }
  if (reason) return { state: 'failed', error: reason }
  if (err instanceof ApiError) {
    if (err.status === 400 && stringField(err.json, 'detail')?.startsWith(UNSUPPORTED_DETAIL_PREFIX)) {
      return { state: 'unsupported' }
    }
    return { state: 'failed', httpStatus: err.status }
  }
  return { state: 'failed', error: 'processing failed' }
}

export function isSettledState(state: UploadEntryState): boolean {
  return SETTLED_STATES.has(state)
}

/** Whether "clear finished" removes the entry; failed and rejected files stay. */
export function isClearableEntry(entry: UploadBatchEntry): boolean {
  return CLEARABLE_STATES.has(entry.state)
}

export function clearFinishedEntries(entries: readonly UploadBatchEntry[]): UploadBatchEntry[] {
  return entries.filter(entry => !isClearableEntry(entry))
}

/**
 * Cancels the waiting entry at `index`, or every waiting entry without an index.
 * A file whose request is already running keeps its state and reports its outcome.
 */
export function cancelWaitingEntries<E extends UploadBatchEntry>(entries: readonly E[], index?: number): E[] {
  return entries.map((entry, i) =>
    entry.state === 'waiting' && (index === undefined || index === i) ? { ...entry, state: 'cancelled' } : entry,
  )
}

export function summarizeBatch(entries: readonly UploadBatchEntry[]): UploadBatchSummary {
  const summary: UploadBatchSummary = {
    total: entries.length,
    settled: 0,
    imported: 0,
    updated: 0,
    processed: 0,
    duplicate: 0,
    unsupported: 0,
    failed: 0,
    cancelled: 0,
    finished: false,
  }
  for (const entry of entries) {
    if (!isSettledState(entry.state)) continue
    summary.settled += 1
    if (entry.state === 'imported') summary.imported += 1
    else if (entry.state === 'updated') summary.updated += 1
    else if (entry.state === 'processed') summary.processed += 1
    else if (entry.state === 'duplicate') summary.duplicate += 1
    else if (entry.state === 'unsupported') summary.unsupported += 1
    else if (entry.state === 'cancelled') summary.cancelled += 1
    else summary.failed += 1
  }
  summary.finished = summary.total > 0 && summary.settled === summary.total
  return summary
}
