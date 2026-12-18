import type { KomootImportSelection } from './importLabels'

export function saveImportJob(storageKey: string, jobId: string, selection?: KomootImportSelection) {
  // Keep one last-known pointer. Async completion must never delete it: a separate
  // tab can replace it between a read and a delete. Terminal jobs are ignored on restore.
  try {
    localStorage.setItem(storageKey, JSON.stringify({ jobId, selection }))
  } catch {
    // Reconnect storage is optional; the current panel can still follow the accepted job.
  }
}

export function readSavedImportJob(storageKey: string): string | null {
  try {
    return localStorage.getItem(storageKey)
  } catch {
    return null
  }
}
