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
  /** Consecutive failed rechecks while the host is still marked reachable. */
  failStreak: number
}

export type OwnOriginProbeStatus = 'idle' | 'reachable' | 'unreachable'

const hostEntries = new Map<string, HostProbeEntry>()
/** Number of mounted maps per host that currently use an external base layer. */
const watchCounts = new Map<string, number>()
let tickTimer: ReturnType<typeof setInterval> | null = null
let fallbackToastShown = false
let ownOriginStatus: OwnOriginProbeStatus = 'idle'
let ownOriginPromise: Promise<OwnOriginProbeStatus> | null = null
let ownOriginLastAttemptAt = 0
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

/**
 * Reachability of the Skadia server itself, which serves the offline base
 * map. Checked only after an external host failed: when the internet is gone
 * and the server is remote, switching to the offline map would not help.
 */
export function getOwnOriginProbeStatus(): OwnOriginProbeStatus {
  return ownOriginStatus
}

export function subscribeExternalBaseProbe(listener: () => void): () => void {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

/**
 * Atomically marks the offline-fallback toast as shown. Returns true only for
 * the first caller so concurrent maps never emit duplicates; it is armed again
 * once an external host is reachable again.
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

/** Path on the own origin that serves the offline base map's TileJSON. */
const OWN_ORIGIN_PROBE_PATH = '/api/v1/tiles/basemap'

function probeOwnOrigin(): Promise<OwnOriginProbeStatus> {
  if (ownOriginPromise) return ownOriginPromise
  ownOriginLastAttemptAt = Date.now()
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), EXTERNAL_BASE_PROBE_TIMEOUT_MS)
  const origin = typeof window !== 'undefined' ? window.location.origin : ''
  // Any HTTP answer (also 401 without credentials) shows the server is reachable.
  const run: Promise<OwnOriginProbeStatus> = fetch(`${origin}${OWN_ORIGIN_PROBE_PATH}`, {
    method: 'GET',
    cache: 'no-store',
    signal: controller.signal,
  })
    .then(response => {
      response.body?.cancel?.().catch(() => {})
      return 'reachable' as const
    })
    .catch(() => 'unreachable' as const)
    .then(result => {
      clearTimeout(timer)
      if (ownOriginPromise !== run) return result
      ownOriginPromise = null
      const changed = ownOriginStatus !== result
      ownOriginStatus = result
      if (changed) notify()
      return result
    })
  ownOriginPromise = run
  return run
}

/** Failed rechecks in a row before a reachable host counts as unreachable. */
const REACHABLE_FAILURES_TO_FLIP = 2

function browserReportsOffline(): boolean {
  return typeof navigator !== 'undefined' && navigator.onLine === false
}

function runProbe(entry: HostProbeEntry): Promise<'reachable' | 'unreachable'> {
  entry.lastAttemptAt = Date.now()
  const run = fetchProbe(entry.target).then(async result => {
    if (hostEntries.get(entry.target.origin) !== entry || entry.promise !== run) return result
    if (result === 'reachable') {
      entry.failStreak = 0
      if (entry.status === 'unreachable') fallbackToastShown = false
    } else if (entry.status === 'reachable') {
      // One lost request must not move every map: require a second failure
      // (rechecked after the minimum gap) unless the browser reports offline.
      entry.failStreak += 1
      if (entry.failStreak < REACHABLE_FAILURES_TO_FLIP && !browserReportsOffline()) {
        entry.promise = null
        return result
      }
    }
    if (result === 'unreachable') {
      // Publish an unreachable host only together with the own server's
      // status, so maps never switch to an offline map that cannot load.
      await probeOwnOrigin()
      if (hostEntries.get(entry.target.origin) !== entry || entry.promise !== run) return result
    }
    entry.promise = null
    const changed = entry.status !== result
    entry.status = result
    if (changed) notify()
    return result
  })
  entry.promise = run
  return run
}

/**
 * Runs a browser reachability check per external host. Concurrent callers
 * targeting the same host share the same in-flight promise, and a settled
 * result is reused. While a map watches the host (watchExternalBaseHost) it
 * is checked again in the background, so maps follow a connection that drops
 * or comes back.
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

  const entry: HostProbeEntry = { status: 'pending', promise: null, target, lastAttemptAt: 0, failStreak: 0 }
  hostEntries.set(target.origin, entry)
  notify()
  return runProbe(entry)
}

function probeHost(originKey: string, minGapMs: number): void {
  const entry = hostEntries.get(originKey)
  if (!entry || entry.promise) return
  if (entry.status !== 'reachable' && entry.status !== 'unreachable') return
  if (Date.now() - entry.lastAttemptAt < minGapMs) return
  void runProbe(entry)
}

/**
 * Probes an unreachable host again when the user explicitly picks that
 * layer. Calls within EXTERNAL_BASE_REPROBE_MIN_GAP_MS of the last attempt
 * are ignored.
 */
export function retryExternalBaseProbe(originKey: string | null | undefined): void {
  if (!originKey) return
  if (hostEntries.get(originKey)?.status !== 'unreachable') return
  probeHost(originKey, EXTERNAL_BASE_REPROBE_MIN_GAP_MS)
}

/** Delay until a watched host is due for its next check. */
function dueAfterMs(entry: HostProbeEntry): number {
  if (entry.status === 'unreachable') return EXTERNAL_BASE_REPROBE_INTERVAL_MS
  if (entry.failStreak > 0) return EXTERNAL_BASE_REPROBE_MIN_GAP_MS
  return EXTERNAL_BASE_RECHECK_INTERVAL_MS
}

function pageHidden(): boolean {
  return typeof document !== 'undefined' && document.visibilityState === 'hidden'
}

/**
 * Checks every watched host whose last check is older than its interval.
 * Driven by the age of the last check, not by a timer phase, so mounting
 * and unmounting maps never postpones a check. Skipped while the page is
 * hidden; becoming visible runs it at once.
 */
function checkWatchedHosts(): void {
  if (pageHidden()) return
  for (const origin of watchCounts.keys()) {
    const entry = hostEntries.get(origin)
    if (entry) probeHost(origin, dueAfterMs(entry))
  }
  if (ownOriginStatus === 'unreachable' && Date.now() - ownOriginLastAttemptAt >= EXTERNAL_BASE_REPROBE_INTERVAL_MS) {
    void probeOwnOrigin()
  }
}

/** Tick of the background check; each host keeps its own interval. */
const WATCH_TICK_MS = 5_000

/**
 * Registers a mounted map that uses an external base layer from this host.
 * While at least one map watches a host, a reachable host is checked again
 * every EXTERNAL_BASE_RECHECK_INTERVAL_MS and an unreachable one every
 * EXTERNAL_BASE_REPROBE_INTERVAL_MS (not while the page is hidden), and at
 * once when the browser reports going offline or online. Returns an
 * idempotent unwatch.
 */
export function watchExternalBaseHost(originKey: string): () => void {
  watchCounts.set(originKey, (watchCounts.get(originKey) ?? 0) + 1)
  if (tickTimer === null) {
    tickTimer = setInterval(checkWatchedHosts, WATCH_TICK_MS)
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
    if (watchCounts.size === 0 && tickTimer !== null) {
      clearInterval(tickTimer)
      tickTimer = null
    }
  }
}

function onBrowserOffline(): void {
  // A hidden page skips this; becoming visible runs the regular check.
  if (pageHidden()) return
  for (const origin of watchCounts.keys()) {
    if (hostEntries.get(origin)?.status === 'reachable') probeHost(origin, EXTERNAL_BASE_REPROBE_MIN_GAP_MS)
  }
}

function onBrowserOnline(): void {
  // Coming back online skips the minimum gap so a short drop does not keep
  // the offline map for a full interval.
  for (const [origin, entry] of hostEntries) {
    if (entry.status === 'unreachable') probeHost(origin, 0)
  }
  if (ownOriginStatus === 'unreachable') void probeOwnOrigin()
}

if (typeof window !== 'undefined') {
  window.addEventListener('online', onBrowserOnline)
  window.addEventListener('offline', onBrowserOffline)
}
if (typeof document !== 'undefined') {
  document.addEventListener('visibilitychange', checkWatchedHosts)
}

/** Resets session-level probe and toast state (test helper only). */
export function resetOfflineFallbackProbeForTests(): void {
  hostEntries.clear()
  watchCounts.clear()
  if (tickTimer !== null) {
    clearInterval(tickTimer)
    tickTimer = null
  }
  fallbackToastShown = false
  ownOriginStatus = 'idle'
  ownOriginPromise = null
  ownOriginLastAttemptAt = 0
  listeners.clear()
}
