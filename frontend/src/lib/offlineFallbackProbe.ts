import type { MapLayer } from '@/api/mapLayers'
import { expandSwitch } from '@/lib/mapStyles'

export type ExternalBaseProbeStatus = 'idle' | 'pending' | 'reachable' | 'unreachable'

export const EXTERNAL_BASE_PROBE_TIMEOUT_MS = 3000
/** Delay before an unreachable host is probed again in the background. */
export const EXTERNAL_BASE_REPROBE_INTERVAL_MS = 60_000
/** Minimum spacing between re-probes of one host, whatever triggers them. */
export const EXTERNAL_BASE_REPROBE_MIN_GAP_MS = 10_000
/**
 * Interval at which a reachable host that a mounted map still uses is checked
 * again, so a connection lost mid-session moves maps to the offline layer.
 */
export const EXTERNAL_BASE_RECHECK_INTERVAL_MS = 60_000

export interface ExternalProbeTarget {
  url: string
  origin: string
  kind: 'raster' | 'vector'
}

function currentOrigin(override?: string): string {
  const raw = override ?? (typeof window !== 'undefined' ? window.location.origin : '')
  return raw.replace(/\/+$/, '')
}

/**
 * Resolves the browser probe target for an external base layer.
 * Returns null for same-origin layers, offline layers, or templates with
 * unsupported placeholders (e.g. `{-y}`, `{quadkey}`, `{bbox-epsg-3857}`) so
 * those layers are not falsely forced into offline fallback.
 */
export function resolveExternalProbeTarget(layer: MapLayer, originOverride?: string): ExternalProbeTarget | null {
  const origin = currentOrigin(originOverride)

  if (layer.source_kind === 'protomaps_offline') {
    return null
  }

  if (layer.source_kind === 'raster_tiles') {
    if (!layer.url_template) return null
    const template = expandSwitch(layer.url_template)[0]
    const z = Math.max(0, layer.min_zoom ?? 0)
    const candidate = template
      .replace(/\{z\}/gi, String(z))
      .replace(/\{x\}/gi, '0')
      .replace(/\{y\}/gi, '0')
      .replace(/\{r(?:atio)?\}/gi, '')
      .replace(/\{s\}/gi, 'a')
    if (/\{[^}]+\}/.test(candidate)) {
      return null
    }
    try {
      const parsed = new URL(candidate, origin || 'http://localhost')
      if (origin && parsed.origin === origin) return null
      return { url: parsed.toString(), origin: parsed.origin, kind: 'raster' }
    } catch {
      return null
    }
  }

  if (layer.source_kind === 'vector_style') {
    if (!layer.style_url) return null
    try {
      const parsed = new URL(layer.style_url, origin || 'http://localhost')
      if (origin && parsed.origin === origin) return null
      return { url: parsed.toString(), origin: parsed.origin, kind: 'vector' }
    } catch {
      return null
    }
  }

  return null
}

/** Returns true when the base layer loads tiles or styles from an external origin that can be probed. */
export function isExternalBaseLayer(layer: MapLayer, originOverride?: string): boolean {
  return resolveExternalProbeTarget(layer, originOverride) !== null
}

/**
 * Checks whether the response Content-Type matches the expected resource kind.
 * Rejects captive-portal HTML or plain-text responses even on HTTP 200.
 */
export function isExpectedProbeContentType(kind: 'raster' | 'vector', contentType: string | null): boolean {
  if (!contentType) return false
  const mime = contentType.split(';')[0].trim().toLowerCase()
  if (kind === 'raster') {
    return mime.startsWith('image/')
  }
  return mime === 'application/json' || mime.endsWith('+json')
}

interface HostProbeEntry {
  status: ExternalBaseProbeStatus
  promise: Promise<'reachable' | 'unreachable'> | null
  target: ExternalProbeTarget
  /** Time the last request for this host started (ms since epoch). */
  lastAttemptAt: number
  retryTimer: ReturnType<typeof setTimeout> | null
}

const hostEntries = new Map<string, HostProbeEntry>()
/** Number of mounted maps per host that currently use an external base layer. */
const watchCounts = new Map<string, number>()
let recheckTimer: ReturnType<typeof setInterval> | null = null
let fallbackToastShown = false
const listeners = new Set<() => void>()

function notify(): void {
  for (const listener of listeners) {
    listener()
  }
}

export function getExternalBaseProbeStatus(originKey?: string | null): ExternalBaseProbeStatus {
  if (!originKey) return 'idle'
  return hostEntries.get(originKey)?.status ?? 'idle'
}

export function subscribeExternalBaseProbe(listener: () => void): () => void {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

/**
 * Atomically marks the offline-fallback toast as shown for the current session.
 * Returns true only for the first caller so concurrent maps never emit duplicates.
 */
export function consumeOfflineFallbackToast(): boolean {
  if (fallbackToastShown) return false
  fallbackToastShown = true
  return true
}

async function fetchProbe(target: ExternalProbeTarget): Promise<'reachable' | 'unreachable'> {
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), EXTERNAL_BASE_PROBE_TIMEOUT_MS)
  try {
    const response = await fetch(target.url, {
      method: 'GET',
      mode: 'cors',
      cache: 'no-store',
      signal: controller.signal,
    })
    response.body?.cancel?.().catch(() => {})
    return response.ok && isExpectedProbeContentType(target.kind, response.headers.get('content-type'))
      ? 'reachable'
      : 'unreachable'
  } catch {
    return 'unreachable'
  } finally {
    clearTimeout(timer)
  }
}

function scheduleReprobe(entry: HostProbeEntry): void {
  if (entry.retryTimer !== null) clearTimeout(entry.retryTimer)
  entry.retryTimer = setTimeout(() => {
    entry.retryTimer = null
    retryExternalBaseProbe(entry.target.origin)
  }, EXTERNAL_BASE_REPROBE_INTERVAL_MS)
}

function runProbe(entry: HostProbeEntry): Promise<'reachable' | 'unreachable'> {
  entry.lastAttemptAt = Date.now()
  const run = fetchProbe(entry.target).then(result => {
    if (hostEntries.get(entry.target.origin) !== entry || entry.promise !== run) return result
    entry.promise = null
    const changed = entry.status !== result
    entry.status = result
    if (result === 'unreachable') {
      scheduleReprobe(entry)
    }
    if (changed) notify()
    return result
  })
  entry.promise = run
  return run
}

/**
 * Runs a browser reachability check per external host. Concurrent callers
 * targeting the same host share the same in-flight promise, and a settled
 * result is reused. An unreachable host is probed again in the background
 * (see retryExternalBaseProbe); its status stays `unreachable` until a
 * re-probe succeeds, so maps keep the fallback instead of reloading.
 */
export function probeExternalBaseLayer(layer: MapLayer, originOverride?: string): Promise<'reachable' | 'unreachable'> {
  const target = resolveExternalProbeTarget(layer, originOverride)
  if (!target) {
    return Promise.resolve('reachable')
  }

  const existing = hostEntries.get(target.origin)
  if (existing) {
    if (existing.promise) return existing.promise
    if (existing.status === 'reachable' || existing.status === 'unreachable') {
      return Promise.resolve(existing.status)
    }
  }

  const entry: HostProbeEntry = { status: 'pending', promise: null, target, lastAttemptAt: 0, retryTimer: null }
  hostEntries.set(target.origin, entry)
  notify()
  return runProbe(entry)
}

/**
 * Probes an unreachable host again, e.g. when the browser comes back online
 * or the user explicitly picks that layer. Calls within
 * EXTERNAL_BASE_REPROBE_MIN_GAP_MS of the last attempt are ignored.
 */
export function retryExternalBaseProbe(originKey: string | null | undefined): void {
  if (!originKey) return
  const entry = hostEntries.get(originKey)
  if (!entry || entry.status !== 'unreachable' || entry.promise) return
  if (Date.now() - entry.lastAttemptAt < EXTERNAL_BASE_REPROBE_MIN_GAP_MS) return
  void runProbe(entry)
}

function retryAllUnreachable(): void {
  for (const origin of hostEntries.keys()) {
    retryExternalBaseProbe(origin)
  }
}

/**
 * Probes a reachable host that a map still uses again (rate-limited like
 * retries). An unreachable host already has its own background retry.
 */
function recheckReachableHost(originKey: string): void {
  const entry = hostEntries.get(originKey)
  if (!entry || entry.status !== 'reachable' || entry.promise) return
  if (Date.now() - entry.lastAttemptAt < EXTERNAL_BASE_REPROBE_MIN_GAP_MS) return
  void runProbe(entry)
}

function recheckWatchedHosts(): void {
  if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return
  for (const origin of watchCounts.keys()) {
    recheckReachableHost(origin)
  }
}

/**
 * Registers a mounted map that uses an external base layer from this host.
 * While at least one map watches a host, its reachability is rechecked every
 * EXTERNAL_BASE_RECHECK_INTERVAL_MS (skipped while the page is hidden) and
 * when the browser reports going offline. Returns an idempotent unwatch.
 */
export function watchExternalBaseHost(originKey: string): () => void {
  watchCounts.set(originKey, (watchCounts.get(originKey) ?? 0) + 1)
  if (recheckTimer === null) {
    recheckTimer = setInterval(recheckWatchedHosts, EXTERNAL_BASE_RECHECK_INTERVAL_MS)
  }
  let active = true
  return () => {
    if (!active) return
    active = false
    const remaining = (watchCounts.get(originKey) ?? 1) - 1
    if (remaining > 0) {
      watchCounts.set(originKey, remaining)
    } else {
      watchCounts.delete(originKey)
    }
    if (watchCounts.size === 0 && recheckTimer !== null) {
      clearInterval(recheckTimer)
      recheckTimer = null
    }
  }
}

if (typeof window !== 'undefined') {
  window.addEventListener('online', retryAllUnreachable)
  window.addEventListener('offline', recheckWatchedHosts)
}
if (typeof document !== 'undefined') {
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState !== 'visible') return
    retryAllUnreachable()
    recheckWatchedHosts()
  })
}

/** Resets session-level probe and toast state (test helper only). */
export function resetOfflineFallbackProbeForTests(): void {
  for (const entry of hostEntries.values()) {
    if (entry.retryTimer !== null) clearTimeout(entry.retryTimer)
  }
  hostEntries.clear()
  watchCounts.clear()
  if (recheckTimer !== null) {
    clearInterval(recheckTimer)
    recheckTimer = null
  }
  fallbackToastShown = false
  listeners.clear()
}
