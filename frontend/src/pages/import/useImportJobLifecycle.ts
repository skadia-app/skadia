import { useEffect, type RefObject } from 'react'
import { ApiError } from '@/api/client'
import { fetchImportJob } from '@/hooks/fetchImportJob'
import { readSavedImportJob } from './importJobStorage'
import { isImportJobTerminal } from '@/hooks/useImportJobPolling'

interface ReconnectOptions<Selection> {
  storageKey: string
  /** Job to show in place of the one this browser started last. */
  requestedJobId?: string
  hasAcknowledgedJobRef: RefObject<boolean>
  fetchJob: (id: string, signal: AbortSignal) => Promise<{ status: string }>
  onReconnect: (id: string) => void
  onStoredSelection?: (selection: Selection) => void
}

function parseSnapshot<Selection>(saved: string | null): { jobId: string; selection?: Selection } | null {
  if (!saved) return null
  try {
    const snapshot = JSON.parse(saved)
    return typeof snapshot?.jobId === 'string' && snapshot.jobId.trim() ? snapshot : null
  } catch {
    return null
  }
}

export function useImportJobReconnect<Selection = unknown>({
  storageKey,
  requestedJobId,
  hasAcknowledgedJobRef,
  fetchJob,
  onReconnect,
  onStoredSelection,
}: ReconnectOptions<Selection>) {
  // Restore once for each mounted provider panel and requested job, not after later renders or translation updates.
  useEffect(() => {
    // An import started here earlier does not hold up one asked for now. One started from now on does.
    if (requestedJobId) hasAcknowledgedJobRef.current = false
    const saved = readSavedImportJob(storageKey)
    const snapshot = parseSnapshot<Selection>(saved)
    const jobId = requestedJobId || snapshot?.jobId
    if (!jobId) return
    const selection = snapshot?.jobId === jobId ? snapshot.selection : undefined
    const lifetime = new AbortController()
    let retryTimer: ReturnType<typeof setTimeout> | undefined
    const stillRestoring = () =>
      !lifetime.signal.aborted && !hasAcknowledgedJobRef.current && readSavedImportJob(storageKey) === saved

    async function reconnect(jobId: string) {
      if (!stillRestoring()) return
      try {
        const job = await fetchImportJob(signal => fetchJob(jobId, signal), lifetime.signal)
        if (!stillRestoring() || isImportJobTerminal(job.status)) return
        if (selection) onStoredSelection?.(selection)
        onReconnect(jobId)
      } catch (error) {
        // Missing/forbidden jobs cannot be restored; keep the shared pointer intact.
        if (error instanceof ApiError && [401, 403, 404].includes(error.status)) return
        if (stillRestoring()) retryTimer = setTimeout(() => void reconnect(jobId), 2000)
      }
    }

    void reconnect(jobId)
    return () => {
      lifetime.abort()
      clearTimeout(retryTimer)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [requestedJobId])
}

export function useImportJobCompletion(
  job: { id: string; status: string } | null,
  setImporting: (importing: boolean) => void,
) {
  useEffect(() => {
    if (job && isImportJobTerminal(job.status)) {
      setImporting(false)
    }
    // Completion is triggered by a terminal response.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [job])
}
