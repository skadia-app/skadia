// Loads a document from another server within limits for size and time.

export type LoadProblem =
  /** No answer, or one the browser must not read. */
  'unreachable' | 'timeout' | 'too_large'

export interface LoadedDocument {
  bytes: Uint8Array<ArrayBuffer>
  ok: boolean
  status: number
  contentType: string | null
}

interface LoadLimits {
  signal: AbortSignal
  maxBytes: number
  /** Ends the time for the answer, also that of several requests together. */
  timeout: AbortSignal
  headers?: Record<string, string>
}

/** Reads an answer up to the limit, null when it is larger. */
async function readLimited(response: Response, maxBytes: number): Promise<Uint8Array<ArrayBuffer> | null> {
  if (Number(response.headers.get('content-length')) > maxBytes) {
    await response.body?.cancel()
    return null
  }
  const reader = response.body?.getReader()
  const chunks: Uint8Array<ArrayBuffer>[] = []
  let size = 0
  while (reader) {
    const { done, value } = await reader.read()
    if (done) break
    size += value.length
    if (size > maxBytes) {
      await reader.cancel()
      return null
    }
    chunks.push(value)
  }
  return new Uint8Array(await new Blob(chunks).arrayBuffer())
}

/** Sends no cookies, and a login only when the caller adds one. Resolves to null when `signal` stops it. */
export async function loadLimited(
  address: string,
  { signal, maxBytes, timeout, headers }: LoadLimits,
): Promise<LoadedDocument | { problem: LoadProblem } | null> {
  try {
    const response = await fetch(address, {
      mode: 'cors',
      credentials: 'omit',
      headers,
      signal: AbortSignal.any([signal, timeout]),
    })
    const bytes = await readLimited(response, maxBytes)
    if (signal.aborted) return null
    if (bytes === null) return { problem: 'too_large' }
    return { bytes, ok: response.ok, status: response.status, contentType: response.headers.get('content-type') }
  } catch {
    if (signal.aborted) return null
    return { problem: timeout.aborted ? 'timeout' : 'unreachable' }
  }
}
