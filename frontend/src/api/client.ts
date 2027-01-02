import { getToken, refreshToken, clearToken, redirectToLogin } from '@/lib/auth'
import { authSession } from '@/lib/authSession'

export const API_BASE = import.meta.env.VITE_API_BASE_URL ?? '/api/v1'

interface RequestOptions extends Omit<RequestInit, 'body'> {
  /** Sent as JSON, except for a Blob, whose bytes go as they are. */
  body?: unknown
  retryAfterRefresh?: boolean
}

// ────────────────────────────────────────────────────────────────────────────
// ETag cache — strong validators emitted by GET /routes/{id} (and any future
// resource that opts in) are stashed here per cache-key. PATCH / PUT calls to
// the same key automatically inherit `If-Match`, giving the backend an
// optimistic-concurrency token without each call site having to track it.
//
// The cache is in-memory and module-scoped — no persistence across reloads.
// That is intentional: a stale ETag would cause a 412 false-positive after a
// reload, and re-fetching the resource on mount yields a fresh token anyway.
// ────────────────────────────────────────────────────────────────────────────

/** Cache key collapses the query string so `?sort=foo` GETs do not pollute the
 *  resource's PATCH precondition. Resource identity lives in the path. */
function etagCacheKey(path: string): string {
  const qs = path.indexOf('?')
  return qs >= 0 ? path.slice(0, qs) : path
}

/** Visible for tests / logout flows: drop all cached ETags. */
export function clearETagCache(): void {
  authSession.etags.clear()
}

/** Visible for tests: read the cached ETag for a path, if any. */
export function getCachedETag(path: string): string | undefined {
  return authSession.etags.get(etagCacheKey(path))
}

/**
 * Explicitly store an ETag for a path. Called by higher-level code (e.g.
 * useRoutePlanner) when the user explicitly accepts a conflict-response body
 * and the cache must be advanced to the server's current version before the
 * next write.
 */
export function storeETagForPath(path: string, etag: string): void {
  authSession.etags.set(etagCacheKey(path), etag)
}

/** Authenticated API client with automatic token refresh on 401 */
export async function apiClient<T>(path: string, options: RequestOptions = {}): Promise<T> {
  return parseApiSuccess<T>(await apiResponse(path, options))
}

// Streaming callers consume the body themselves after the usual session and status checks.
export async function apiResponse(path: string, options: RequestOptions = {}): Promise<Response> {
  const session = authSession
  const response = await authenticatedResponse(
    () => doFetch(path, options),
    options.retryAfterRefresh ?? isIdempotentMethod(options.method),
  )
  if (session !== authSession) throw new ApiError(401, 'Unauthorized')
  // Only successful responses update the ETag cache. Callers must explicitly
  // accept the server state after a precondition failure before retrying a write.
  maybeStoreETag(path, response, options)
  return response
}

async function authenticatedResponse(send: () => Promise<Response>, retryAfterRefresh: boolean): Promise<Response> {
  const session = authSession
  const response = await send()
  if (session !== authSession) throw new ApiError(401, 'Unauthorized')

  if (response.status !== 401) {
    if (!response.ok) throw await apiErrorFrom412OrResponse(response)
    return response
  }

  const refreshed = await refreshToken()
  if (!refreshed || session !== authSession) {
    if (!getToken()) redirectToLogin()
    throw new ApiError(401, 'Unauthorized')
  }
  if (!retryAfterRefresh) throw await apiErrorFromResponse(response)

  const retry = await send()
  if (session !== authSession) throw new ApiError(401, 'Unauthorized')
  if (!retry.ok) throw await apiErrorFromResponse(retry)
  return retry
}

async function parseApiSuccess<T>(response: Response): Promise<T> {
  if (response.status === 204) return null as T
  // 202 may or may not have a JSON body; only parse if Content-Type indicates JSON
  if (response.status === 202) {
    const ct = response.headers.get('content-type') ?? ''
    if (ct.includes('application/json')) return response.json() as Promise<T>
    return null as T
  }
  return response.json() as Promise<T>
}

export async function throwOnApiResponse<T = unknown>(response: Response | Promise<Response>): Promise<T> {
  const res = await response
  if (!res.ok) throw await apiErrorFromResponse(res)
  if (res.status === 204) return null as T

  const ct = res.headers?.get('content-type') ?? ''
  if (res.status === 202 && !/\bjson\b/.test(ct)) return null as T
  if (!/\bjson\b/.test(ct)) return null as T

  return res.json() as Promise<T>
}

/** Store a server-issued ETag against the resource path so a subsequent PATCH /
 *  PUT can use it as `If-Match`. Only successful GET / PATCH / PUT / POST
 *  responses with an ETag header populate the cache — DELETE 204s and other
 *  empty responses are no-ops. */
function maybeStoreETag(path: string, response: Response, options: RequestOptions): void {
  const etag = response.headers.get('ETag')
  if (!etag) return
  const method = (options.method ?? 'GET').toUpperCase()
  if (method !== 'GET' && method !== 'PATCH' && method !== 'PUT' && method !== 'POST') return
  authSession.etags.set(etagCacheKey(path), etag)
}

function isIdempotentMethod(method: string | undefined): boolean {
  const normalized = (method ?? 'GET').toUpperCase()
  return normalized === 'GET' || normalized === 'HEAD' || normalized === 'PUT' || normalized === 'DELETE'
}

function resolveApiRequestUrl(path: string): string {
  const trimmed = path.trim()
  // Only relative API paths are allowed so Bearer tokens and credentials
  // can never be sent to an untrusted origin or traverse outside API_BASE.
  if (!trimmed.startsWith('/') || trimmed.startsWith('//') || trimmed.includes('\\')) {
    throw new ApiError(400, 'Invalid API URL')
  }
  const browserOrigin =
    typeof window !== 'undefined' && window.location?.origin ? window.location.origin : 'http://localhost'
  const apiBase = new URL(API_BASE, browserOrigin)
  const apiBasePath = apiBase.pathname.endsWith('/') ? apiBase.pathname : `${apiBase.pathname}/`
  const candidate = new URL(`${API_BASE}${trimmed}`, browserOrigin)

  if (
    candidate.origin !== apiBase.origin ||
    !(candidate.pathname === apiBase.pathname || candidate.pathname.startsWith(apiBasePath))
  ) {
    throw new ApiError(400, 'Invalid API URL')
  }
  return `${API_BASE}${trimmed}`
}

function doFetch(path: string, options: RequestOptions): Promise<Response> {
  const token = getToken()
  const headers: Record<string, string> = {
    ...(options.headers as Record<string, string> | undefined),
  }

  if (token) {
    headers['Authorization'] = `Bearer ${token}`
  }

  const binary = options.body instanceof Blob ? options.body : undefined
  if (options.body !== undefined && options.body !== null) {
    headers['Content-Type'] = binary ? 'application/octet-stream' : 'application/json'
  }

  // Inject If-Match for write methods that target a previously-cached
  // resource. Caller-supplied If-Match always wins (covers explicit overrides
  // and tests). The wildcard "*" cache value disables auto-injection without
  // removing the entry — useful for forced overwrites.
  const method = (options.method ?? 'GET').toUpperCase()
  if ((method === 'PATCH' || method === 'PUT') && headers['If-Match'] === undefined) {
    const cached = authSession.etags.get(etagCacheKey(path))
    if (cached) headers['If-Match'] = cached
  }

  const url = resolveApiRequestUrl(path)
  const { retryAfterRefresh: _retryAfterRefresh, ...fetchOptions } = options

  return fetch(url, {
    ...fetchOptions,
    headers,
    credentials: 'include',
    body: binary ?? (options.body != null ? JSON.stringify(options.body) : undefined),
  })
}

/**
 * Upload FormData via XHR with optional callback when all bytes are sent (before server response).
 * Useful to distinguish "uploading" and "processing/scanning" phases in the UI.
 */
export function apiUploadWithProgress<T>(path: string, formData: FormData, onUploaded?: () => void): Promise<T> {
  return new Promise((resolve, reject) => {
    let url: string
    try {
      url = resolveApiRequestUrl(path)
    } catch (err) {
      reject(err)
      return
    }
    const session = authSession
    const token = getToken()
    const xhr = new XMLHttpRequest()
    xhr.open('POST', url)
    if (token) xhr.setRequestHeader('Authorization', `Bearer ${token}`)
    xhr.withCredentials = true

    if (onUploaded) {
      xhr.upload.addEventListener('load', onUploaded)
    }

    xhr.addEventListener('load', () => {
      if (session !== authSession || xhr.status === 401) {
        if (session === authSession && token === getToken()) {
          clearToken()
          redirectToLogin()
        }
        reject(new ApiError(401, 'Unauthorized'))
        return
      }
      if (xhr.status < 200 || xhr.status >= 300) {
        reject(apiErrorFromXhr(xhr))
        return
      }
      try {
        resolve(JSON.parse(xhr.responseText) as T)
      } catch {
        reject(new Error('Invalid JSON response'))
      }
    })
    xhr.addEventListener('error', () => reject(new Error('Network error')))
    xhr.send(formData)
  })
}

export interface ApiUploadOptions {
  /**
   * Sent as `Idempotency-Key`. The server then replays the stored response for a
   * repeated key, which makes a single retry after a token refresh safe. Without
   * a key the 401 is surfaced as an error and the request is never repeated.
   */
  idempotencyKey?: string
  signal?: AbortSignal
}

/** Upload FormData with automatic token refresh on 401 */
export async function apiUpload<T>(path: string, formData: FormData, options: ApiUploadOptions = {}): Promise<T> {
  const url = resolveApiRequestUrl(path)
  const session = authSession
  const send = () => {
    const token = getToken()
    const headers: Record<string, string> = {}
    if (token) headers['Authorization'] = `Bearer ${token}`
    if (options.idempotencyKey) headers['Idempotency-Key'] = options.idempotencyKey
    return fetch(url, {
      method: 'POST',
      headers,
      credentials: 'include',
      body: formData,
      signal: options.signal,
    })
  }

  let res = await send()
  if (session !== authSession) throw new ApiError(401, 'Unauthorized')
  if (res.status === 401) {
    const refreshed = await refreshToken()
    if (!refreshed || session !== authSession) {
      if (!getToken()) redirectToLogin()
      throw new ApiError(401, 'Unauthorized')
    }
    if (!options.idempotencyKey) throw await apiErrorFromResponse(res)
    const retryToken = getToken()
    res = await send()
    if (session !== authSession) throw new ApiError(401, 'Unauthorized')
    if (res.status === 401 && retryToken === getToken()) {
      clearToken()
      redirectToLogin()
      throw new ApiError(401, 'Unauthorized')
    }
  }

  if (!res.ok) throw await apiErrorFromResponse(res)
  return res.json() as Promise<T>
}

/**
 * ApiError carries the HTTP status plus the server-provided error payload.
 *
 * `body` is the raw response text (always present, possibly empty). When the
 * server answered with `content-type: application/json` and the payload
 * parses, `json` holds the decoded object — callers should discriminate on
 * `json?.error_code` to react to well-known, i18n-stable conditions without
 * matching brittle regex on `message`.
 *
 * Shape of structured JSON bodies produced by the Go backend (non-exhaustive):
 *   { error_code: 'provider_disabled', message: string }
 *   { error_code: 'already_running',   job_id: string, message?: string }
 */
export class ApiError extends Error {
  constructor(
    public readonly status: number,
    public readonly body: string,
    public readonly json?: Record<string, unknown>,
    /**
     * For 412 responses only: the ETag the server returned alongside the
     * current resource state. Callers that accept the conflict body must pass
     * this to storeETagForPath() before the next write to advance the cache.
     */
    public readonly serverETag?: string,
  ) {
    super(`API error ${status}: ${body}`)
    this.name = 'ApiError'
  }
}

/** Reason the server gives for refusing a request; undefined for other failures. */
export function refusalDetail(error: unknown): string | undefined {
  if (!(error instanceof ApiError) || error.status >= 500) return undefined
  const detail = error.json?.detail ?? error.json?.message
  return typeof detail === 'string' && detail !== '' ? detail : undefined
}

/** Build an ApiError from a non-ok fetch Response, parsing JSON when possible. */
async function apiErrorFromResponse(res: Response): Promise<ApiError> {
  const text = await res.text()
  const ct = res.headers.get('content-type') ?? ''
  // Match both `application/json` and RFC 7807 `application/problem+json`.
  if (/\bjson\b/.test(ct) && text.length > 0) {
    try {
      const parsed = JSON.parse(text) as unknown
      if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
        return new ApiError(res.status, text, parsed as Record<string, unknown>)
      }
    } catch {
      /* fall through to raw-text ApiError */
    }
  }
  return new ApiError(res.status, text)
}

/**
 * Build an ApiError for a non-ok response, attaching the server's ETag header
 * value for 412 responses. The ETag is NOT written to the cache here — the
 * caller must explicitly call storeETagForPath() after accepting the conflict
 * body, ensuring the cache only advances when the user deliberately reloads.
 */
async function apiErrorFrom412OrResponse(res: Response): Promise<ApiError> {
  const base = await apiErrorFromResponse(res)
  if (res.status !== 412) return base
  const etag = res.headers.get('ETag') ?? undefined
  return new ApiError(base.status, base.body, base.json, etag)
}

/** Build an ApiError from an XHR response, parsing JSON when possible. */
function apiErrorFromXhr(xhr: XMLHttpRequest): ApiError {
  const text = xhr.responseText ?? ''
  const ct = xhr.getResponseHeader('content-type') ?? ''
  // Match both `application/json` and RFC 7807 `application/problem+json`.
  if (/\bjson\b/.test(ct) && text.length > 0) {
    try {
      const parsed = JSON.parse(text) as unknown
      if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
        return new ApiError(xhr.status, text, parsed as Record<string, unknown>)
      }
    } catch {
      /* fall through to raw-text ApiError */
    }
  }
  return new ApiError(xhr.status, text)
}

// Reads the parameters of a Content-Disposition value; names are lower-cased,
// `;` separates parameters only outside a quoted-string (RFC 6266 §4.1).
function parseHeaderParams(header: string): Map<string, string> {
  const params = new Map<string, string>()
  let i = header.indexOf(';')
  while (i >= 0 && i < header.length) {
    i++
    while (i < header.length && /[\s;]/.test(header[i])) i++
    const nameStart = i
    while (i < header.length && header[i] !== '=' && header[i] !== ';') i++
    const name = header.slice(nameStart, i).trim().toLowerCase()
    if (header[i] !== '=') continue
    i++
    while (i < header.length && /\s/.test(header[i])) i++
    let value = ''
    if (header[i] === '"') {
      i++
      while (i < header.length && header[i] !== '"') {
        if (header[i] === '\\' && i + 1 < header.length) i++
        value += header[i++]
      }
      i++
      while (i < header.length && header[i] !== ';') i++
    } else {
      const valueStart = i
      while (i < header.length && header[i] !== ';') i++
      value = header.slice(valueStart, i).trim()
    }
    if (name && !params.has(name)) params.set(name, value)
  }
  return params
}

// RFC 5987 ext-value: charset'language'percent-encoded-bytes.
function decodeExtValue(value: string): string | undefined {
  const parts = /^([^']*)'[^']*'(.*)$/.exec(value)
  if (!parts || !/^(?:[A-Za-z0-9!#$&+\-.^_`|~]|%[0-9A-Fa-f]{2})*$/.test(parts[2])) return undefined
  try {
    const bytes = Uint8Array.from(
      parts[2].replace(/%([0-9A-Fa-f]{2})/g, (_, hex: string) => String.fromCharCode(Number.parseInt(hex, 16))),
      c => c.charCodeAt(0),
    )
    return new TextDecoder(parts[1] || 'utf-8', { fatal: true }).decode(bytes) || undefined
  } catch {
    return undefined
  }
}

/** Parse the file name from a Content-Disposition header (`filename*` before `filename`). */
export function parseContentDisposition(header: string | null): string | undefined {
  if (!header) return undefined
  const params = parseHeaderParams(header)
  const extended = params.get('filename*')
  return (extended !== undefined ? decodeExtValue(extended) : undefined) || params.get('filename') || undefined
}

function resolveDownloadUrl(path: string): string {
  const url = path.startsWith('http') || path.startsWith('/api/') ? path : `${API_BASE}${path}`
  const browserOrigin = window.location.origin
  const candidate = new URL(url, browserOrigin)
  const apiBase = new URL(API_BASE, browserOrigin)
  const apiBasePath = apiBase.pathname.endsWith('/') ? apiBase.pathname : `${apiBase.pathname}/`

  const sameOriginApiPath = candidate.origin === browserOrigin && candidate.pathname.startsWith('/api/')
  const configuredApiPath =
    candidate.origin === apiBase.origin &&
    (candidate.pathname === apiBase.pathname || candidate.pathname.startsWith(apiBasePath))

  if (!sameOriginApiPath && !configuredApiPath) {
    throw new ApiError(400, 'Invalid download URL')
  }
  return url
}

export function triggerNativeDownload(url: string, filename?: string): void {
  const resolved = resolveDownloadUrl(url)
  const candidate = new URL(resolved, window.location.origin)
  for (const key of candidate.searchParams.keys()) {
    if (/^(ticket|token|secret|signature)$/i.test(key)) {
      throw new ApiError(400, 'Invalid download URL')
    }
  }
  const a = document.createElement('a')
  a.href = resolved
  if (filename) a.download = filename
  a.rel = 'noopener'
  a.style.display = 'none'
  document.body.appendChild(a)
  a.click()
  a.remove()
}

/** Authenticated binary download: fetches a protected URL with auth header and returns a Blob */
export async function apiDownload(
  path: string,
  options?: { method?: string; body?: unknown; signal?: AbortSignal; cache?: RequestCache },
): Promise<{ blob: Blob; filename?: string; headers: Headers }> {
  const session = authSession
  const url = resolveDownloadUrl(path)
  const method = options?.method ?? 'GET'
  const body = method === 'POST' && options?.body !== undefined ? JSON.stringify(options.body) : undefined
  const res = await authenticatedResponse(
    () => {
      const token = getToken()
      const headers: Record<string, string> = {}
      if (token) headers['Authorization'] = `Bearer ${token}`
      if (body !== undefined) headers['Content-Type'] = 'application/json'
      return fetch(url, {
        method,
        headers,
        credentials: 'include',
        cache: options?.cache ?? 'no-cache',
        body,
        signal: options?.signal,
      })
    },
    method === 'GET' || method === 'HEAD',
  )
  const blob = await res.blob()
  if (session !== authSession) throw new ApiError(401, 'Unauthorized')
  const filename = parseContentDisposition(res.headers.get('Content-Disposition'))
  return { blob, filename, headers: res.headers }
}
