import { ApiError } from '@/api/client'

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

export interface UploadBatchEntry {
  filename: string
  state: UploadEntryState
  /** Activity created, updated, or matched as duplicate by the server. */
  activityId?: string
  /** Server-provided reason, set for `failed` entries only. */
  error?: string
  /** HTTP status of a `failed` entry whose response carried no usable reason. */
  httpStatus?: number
}

export type UploadOutcome = Pick<UploadBatchEntry, 'state' | 'activityId' | 'error' | 'httpStatus'>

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
  finished: boolean
}

const SETTLED_STATES: ReadonlySet<UploadEntryState> = new Set([
  'imported',
  'updated',
  'processed',
  'duplicate',
  'unsupported',
  'failed',
])

// The upload handler answers 400 "unsupported or unreadable file: <cause>" and
// carries no machine-readable code. Only the "unsupported format" causes (plain
// and after .gz decompression) mean the format is not supported; corrupt or
// oversized .gz data ("decompress .gz: ...") is a failure with a reason.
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
 *  - `{status: 'completed', data_type: 'non_activity', fit_type}`: monitoring FIT, no activity
 *  - `{activity: {id, ...}, warnings?}`: new single-session activity
 *  - activity object (`id`) or `{parent_id}`: new multisport activity
 */
export function classifyUploadResponse(response: unknown): UploadOutcome {
  const body = asRecord(response)
  if (stringField(body, 'status') === 'duplicate') {
    return { state: 'duplicate', activityId: stringField(body, 'activity_id') }
  }
  const status = stringField(body, 'status')
  if (status === 'completed' && stringField(body, 'data_type') === 'non_activity') {
    return { state: 'processed' }
  }
  if (status === 'enriched' || status === 'replaced') {
    return { state: 'updated', activityId: stringField(body, 'activity_id') }
  }
  const activityId =
    stringField(body, 'activity_id') ??
    stringField(asRecord(body?.activity), 'id') ??
    stringField(body, 'parent_id') ??
    stringField(body, 'id')
  return { state: 'imported', activityId }
}

/** Maps a rejected upload request to a per-file outcome, keeping the server's reason. */
export function classifyUploadError(err: unknown): UploadOutcome {
  if (err instanceof ApiError) {
    const detail = stringField(err.json, 'detail') ?? stringField(err.json, 'message') ?? stringField(err.json, 'error')
    if (err.status === 400 && detail?.startsWith(UNSUPPORTED_DETAIL_PREFIX)) {
      return { state: 'unsupported' }
    }
    // Non-JSON bodies (for example HTML from a reverse proxy) are not shown; the
    // caller renders a generic message with the status instead.
    return detail ? { state: 'failed', error: detail } : { state: 'failed', httpStatus: err.status }
  }
  return { state: 'failed', error: err instanceof Error ? err.message : String(err) }
}

export function isSettledState(state: UploadEntryState): boolean {
  return SETTLED_STATES.has(state)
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
    else summary.failed += 1
  }
  summary.finished = summary.total > 0 && summary.settled === summary.total
  return summary
}
