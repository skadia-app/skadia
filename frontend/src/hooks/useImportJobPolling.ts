import { useEffect, useEffectEvent } from 'react'
import { fetchImportJob } from './fetchImportJob'

const IMPORT_JOB_POLL_MS = 2000

export function isImportJobTerminal(status: string) {
  return status === 'completed' || status === 'failed'
}

export function useImportJobPolling<Job extends { status: string }>(
  jobId: string | null,
  fetchJob: (id: string, signal: AbortSignal) => Promise<Job>,
  onJob: (job: Job) => void,
) {
  const receive = useEffectEvent((id: string, job: Job) => {
    if (jobId === id) onJob(job)
  })

  useEffect(() => {
    if (!jobId) return
    const id = jobId
    const lifetime = new AbortController()
    let timer: ReturnType<typeof setTimeout>

    function schedule() {
      timer = setTimeout(() => {
        void poll()
      }, IMPORT_JOB_POLL_MS)
    }

    async function poll() {
      if (lifetime.signal.aborted) return
      let job: Job
      try {
        job = await fetchImportJob(signal => fetchJob(id, signal), lifetime.signal)
      } catch {
        if (!lifetime.signal.aborted) schedule()
        return
      }
      if (lifetime.signal.aborted) return
      receive(id, job)
      if (!isImportJobTerminal(job.status)) schedule()
    }

    // Wait for each request before scheduling the next so late results cannot rewind the UI.
    schedule()
    return () => {
      lifetime.abort()
      clearTimeout(timer)
    }
  }, [jobId, fetchJob])
}
