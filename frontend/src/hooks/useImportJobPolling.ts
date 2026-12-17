import { useEffect, useEffectEvent } from 'react'

const IMPORT_JOB_POLL_MS = 2000
const IMPORT_JOB_REQUEST_TIMEOUT_MS = 15_000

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
      const request = new AbortController()
      let abortRequest!: () => void
      // A delayed session refresh may not observe the fetch signal.
      const abandoned = new Promise<never>((_, reject) => {
        abortRequest = () => {
          request.abort()
          reject(new Error('Import job status request aborted'))
        }
      })
      lifetime.signal.addEventListener('abort', abortRequest, { once: true })
      const deadlineTimer = setTimeout(abortRequest, IMPORT_JOB_REQUEST_TIMEOUT_MS)

      let job: Job
      try {
        job = await Promise.race([fetchJob(id, request.signal), abandoned])
      } catch {
        if (!lifetime.signal.aborted) schedule()
        return
      } finally {
        clearTimeout(deadlineTimer)
        lifetime.signal.removeEventListener('abort', abortRequest)
      }
      if (request.signal.aborted) return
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
