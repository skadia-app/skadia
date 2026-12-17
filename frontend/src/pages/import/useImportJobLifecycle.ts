import { useEffect, type RefObject } from 'react'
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
    const saved = localStorage.getItem(storageKey)
    if (!saved) return
    const lifetime = new AbortController()
    const stillRestoring = () =>
      !lifetime.signal.aborted && !hasAcknowledgedJobRef.current && localStorage.getItem(storageKey) === saved

    async function reconnect(snapshot: string) {
      try {
        const { jobId, selection } = JSON.parse(snapshot) as { jobId: string; selection?: Selection }
        if (!jobId) {
          return
        }

        const job = await fetchJob(jobId, lifetime.signal)
        if (!stillRestoring()) return
        if (isImportJobTerminal(job.status)) {
          return
        }
        if (selection) onStoredSelection?.(selection)

        onReconnect(jobId)
      } catch {
        // Keep the last-known pointer: reads and deletes are not atomic across tabs.
      }
    }

    void reconnect(saved)
    return () => lifetime.abort()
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
