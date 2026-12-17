import { useEffect, type RefObject } from 'react'
import { ApiError } from '@/api/client'
import { fetchImportJob } from '@/hooks/fetchImportJob'
import { readSavedImportJob } from './importJobStorage'
import { isImportJobTerminal } from '@/hooks/useImportJobPolling'

interface ReconnectOptions<Selection> {
  storageKey: string
  hasAcknowledgedJobRef: RefObject<boolean>
  fetchJob: (id: string, signal: AbortSignal) => Promise<{ status: string }>
  onReconnect: (id: string) => void
  onStoredSelection?: (selection: Selection) => void
}

export function useImportJobReconnect<Selection = unknown>({
  storageKey,
  hasAcknowledgedJobRef,
  fetchJob,
  onReconnect,
  onStoredSelection,
}: ReconnectOptions<Selection>) {
  // Restore once for each mounted provider panel, not after later renders or translation updates.
  useEffect(() => {
    const saved = readSavedImportJob(storageKey)
    if (!saved) return
    let snapshot: { jobId?: unknown; selection?: Selection } | null
    try {
      snapshot = JSON.parse(saved)
    } catch {
      return
    }
    if (typeof snapshot?.jobId !== 'string' || !snapshot.jobId.trim()) return
    const { jobId, selection } = snapshot
    const lifetime = new AbortController()
    let retryTimer: ReturnType<typeof setTimeout> | undefined
    const stillRestoring = () =>
      !lifetime.signal.aborted && !hasAcknowledgedJobRef.current && readSavedImportJob(storageKey) === saved

    async function reconnect() {
      if (!stillRestoring()) return
      try {
        const job = await fetchImportJob(signal => fetchJob(jobId, signal), lifetime.signal)
        if (!stillRestoring() || isImportJobTerminal(job.status)) return
        if (selection) onStoredSelection?.(selection)
        onReconnect(jobId)
      } catch (error) {
        // Missing/forbidden jobs cannot be restored; keep the shared pointer intact.
        if (error instanceof ApiError && [401, 403, 404].includes(error.status)) return
        if (stillRestoring()) retryTimer = setTimeout(() => void reconnect(), 2000)
      }
    }

    void reconnect()
    return () => {
      lifetime.abort()
      clearTimeout(retryTimer)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
}

export function useImportJobCompletion(
  job: { id: string; status: string } | null,
  setImporting: (importing: boolean) => void,
  onCompleted?: () => void,
) {
  useEffect(() => {
    if (job && isImportJobTerminal(job.status)) {
      setImporting(false)
      if (job.status === 'completed') onCompleted?.()
    }
    // Completion is triggered by a terminal response, not a change to the callback.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [job])
}
