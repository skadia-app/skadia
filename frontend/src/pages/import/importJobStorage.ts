import type { KomootImportSelection } from './importLabels'

export function saveImportJob(storageKey: string, jobId: string, selection?: KomootImportSelection) {
  try {
    localStorage.setItem(storageKey, JSON.stringify({ jobId, selection }))
  } catch {
    // Reconnect storage is optional; the current panel can still follow the accepted job.
  }
}

export function removeSavedImportJob(storageKey: string, jobId: string) {
  const saved = localStorage.getItem(storageKey)
  if (!saved) return
  let storedId: string | undefined
  try {
    storedId = (JSON.parse(saved) as { jobId?: string } | null)?.jobId
  } catch {
    // Leave malformed records to reconnect cleanup.
    return
  }
  // Ignore a terminal update when another job already owns the stored pointer.
  if (storedId === jobId) localStorage.removeItem(storageKey)
}
