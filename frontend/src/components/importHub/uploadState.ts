import type { MediaUploadResult } from '@/api/importQueue'
import { clearFinishedEntries, type UploadBatchEntry } from '@/lib/activityUploadBatch'

// The activity endpoint takes one file per request and answers synchronously, so
// the server queue only lists a file once its request has been accepted. The
// batch below is therefore tracked client-side: the full file list is known
// before the first request and every file keeps its own state until dismissed.
export type UploadState =
  | { type: 'idle' }
  | { type: 'batch'; entries: UploadBatchEntry[]; run?: UploadBatchEntry[] }
  | ({ type: 'success'; count: number } & FinishedRun)
  | ({ type: 'media_success'; result: MediaUploadResult; activityEntries?: UploadBatchEntry[] } & FinishedRun)
  | ({ type: 'error'; message: string } & FinishedRun)

interface FinishedRun {
  /** Every file of the finished run, whichever panel shows it and whatever was cleared since. */
  run: UploadBatchEntry[]
}

export function clearFinished(state: UploadState): UploadState {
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
