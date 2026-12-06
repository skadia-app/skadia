import { ApiError } from '@/api/client'

export type UploadEntryState = 'waiting' | 'processing' | 'imported' | 'duplicate' | 'unsupported' | 'failed'

export interface UploadBatchEntry {
  filename: string
  state: UploadEntryState
  /** Activity created, updated, or matched as duplicate by the server. */
  activityId?: string
  /** Server-provided reason, set for `failed` entries only. */
  error?: string
}

export type UploadOutcome = Pick<UploadBatchEntry, 'state' | 'activityId' | 'error'>

export interface UploadBatchSummary {
  total: number
  /** Entries that reached a final state (anything but waiting/processing). */
  settled: number
  imported: number
  duplicate: number
  unsupported: number
  failed: number
  finished: boolean
}

const SETTLED_STATES: ReadonlySet<UploadEntryState> = new Set(['imported', 'duplicate', 'unsupported', 'failed'])

// Detail prefix the upload handler uses when format detection or decompression
// rejects a file (HTTP 400). The endpoint carries no machine-readable code.
const UNSUPPORTED_DETAIL_PREFIX = 'unsupported or unreadable file'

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
    const detail = stringField(err.json, 'detail') ?? stringField(err.json, 'message')
    if (err.status === 400 && detail?.startsWith(UNSUPPORTED_DETAIL_PREFIX)) {
      return { state: 'unsupported' }
    }
    return { state: 'failed', error: detail ?? (err.body.trim() || err.message) }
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
    duplicate: 0,
    unsupported: 0,
    failed: 0,
    finished: false,
  }
  for (const entry of entries) {
    if (!isSettledState(entry.state)) continue
    summary.settled += 1
    if (entry.state === 'imported') summary.imported += 1
    else if (entry.state === 'duplicate') summary.duplicate += 1
    else if (entry.state === 'unsupported') summary.unsupported += 1
    else summary.failed += 1
  }
  summary.finished = summary.total > 0 && summary.settled === summary.total
  return summary
}
