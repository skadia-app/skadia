const IMPORT_JOB_REQUEST_TIMEOUT_MS = 15_000

/** Bound the request even when session refresh or another dependency ignores its signal. */
export async function fetchImportJob<Job>(
  fetchJob: (signal: AbortSignal) => Promise<Job>,
  lifetime: AbortSignal,
): Promise<Job> {
  if (lifetime.aborted) throw new Error('Import job status request aborted')
  const request = new AbortController()
  let abortRequest!: () => void
  const abandoned = new Promise<never>((_, reject) => {
    abortRequest = () => {
      request.abort()
      reject(new Error('Import job status request aborted'))
    }
  })
  lifetime.addEventListener('abort', abortRequest, { once: true })
  const deadlineTimer = setTimeout(abortRequest, IMPORT_JOB_REQUEST_TIMEOUT_MS)
  try {
    return await Promise.race([fetchJob(request.signal), abandoned])
  } finally {
    clearTimeout(deadlineTimer)
    lifetime.removeEventListener('abort', abortRequest)
  }
}
