import type { MapLayer } from '@/api/mapLayers'
import { layerArea, tileInMiddle } from '@/lib/mapLayerArea'
import { layerTileSize } from '@/lib/mapLayerSource'
import { fillTileTemplate, hasTileZoomRange, lowestTileZoom, usesTileExtent } from '@/lib/tileTemplate'

export type ExternalBaseProbeStatus = 'idle' | 'pending' | 'reachable' | 'unreachable'

export const EXTERNAL_BASE_PROBE_TIMEOUT_MS = 3000
/** A map service (WMS) draws the image first, which can take several seconds. */
export const MAP_SERVICE_PROBE_TIMEOUT_MS = 10_000
/** Delay before an unreachable address is probed again in the background. */
export const EXTERNAL_BASE_REPROBE_INTERVAL_MS = 60_000
/** Minimum spacing between re-probes of one address, whatever triggers them. */
export const EXTERNAL_BASE_REPROBE_MIN_GAP_MS = 10_000
/**
 * Interval at which a reachable address that a mounted map still uses is checked
 * again, so a connection lost mid-session moves maps to the offline layer.
 */
export const EXTERNAL_BASE_RECHECK_INTERVAL_MS = 60_000

export interface ExternalProbeTarget {
  url: string
  kind: 'raster' | 'vector' | 'map_service'
}

function currentOrigin(override?: string): string {
  const raw = override ?? (typeof window !== 'undefined' ? window.location.origin : '')
  return raw.replace(/\/+$/, '')
}

/**
 * Resolves the browser probe target for an external base layer: a tile in the
 * middle of its area, or the first one of the whole world.
 * Returns null for offline layers and those of the Skadia server, for templates with
 * unsupported placeholders, and for map services (WMS) without an area: many
 * refuse the extent of the whole world, which would falsely force them into
 * offline fallback.
 */
export function resolveExternalProbeTarget(layer: MapLayer, originOverride?: string): ExternalProbeTarget | null {
  const origin = currentOrigin(originOverride)

  // The Skadia server also reaches maps in the home network without internet.
  if (layer.source_kind === 'protomaps_offline' || layer.proxy_through_backend) {
    return null
  }

  if (layer.source_kind === 'raster_tiles') {
    const { url_template: template, min_zoom: minZoom, max_zoom: maxZoom } = layer
    const area = layerArea(layer)
    if (!template || !hasTileZoomRange(template, minZoom, maxZoom) || (area === null && usesTileExtent(template)))
      return null
    const tile = area
      ? tileInMiddle(area, template, minZoom, maxZoom)
      : { z: lowestTileZoom(template, minZoom), x: 0, y: 0 }
    if (tile === null) return null
    const candidate = fillTileTemplate(template, tile, layerTileSize(layer))
    if (candidate === null) return null
    try {
      const parsed = new URL(candidate, origin || 'http://localhost')
      if (origin && parsed.origin === origin) return null
      return { url: parsed.toString(), kind: usesTileExtent(template) ? 'map_service' : 'raster' }
    } catch {
      return null
    }
  }

  if (layer.source_kind === 'vector_style') {
    if (!layer.style_url) return null
    try {
      const parsed = new URL(layer.style_url, origin || 'http://localhost')
      if (origin && parsed.origin === origin) return null
      return { url: parsed.toString(), kind: 'vector' }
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

/** What tile servers send that do not name the image type. Maps show such tiles. */
const UNNAMED_IMAGE_TYPES: ReadonlySet<string> = new Set(['', 'application/octet-stream', 'binary/octet-stream'])

/**
 * Checks whether the response Content-Type matches the expected resource kind.
 * Rejects captive-portal HTML or plain-text responses even on HTTP 200.
 */
export function isExpectedProbeContentType(kind: 'raster' | 'vector', contentType: string | null): boolean {
  const mime = (contentType ?? '').split(';')[0].trim().toLowerCase()
  if (kind === 'raster') {
    return mime.startsWith('image/') || UNNAMED_IMAGE_TYPES.has(mime)
  }
  return mime === 'application/json' || mime.endsWith('+json')
}

/**
 * Answers of a tile server that has no tile at the checked position, as
 * regional maps do for the whole-world tile. The server itself works.
 */
export const NO_TILE_STATUSES: ReadonlySet<number> = new Set([204, 404, 410])

interface ProbeEntry {
  status: ExternalBaseProbeStatus
  promise: Promise<'reachable' | 'unreachable'> | null
  target: ExternalProbeTarget
  /** Time the last request for this address started (ms since epoch). */
  lastAttemptAt: number
  /** Consecutive failed rechecks while the address is still marked reachable. */
  failStreak: number
}

export type OwnOriginProbeStatus = 'idle' | 'reachable' | 'unreachable'

const probeEntries = new Map<string, ProbeEntry>()
/** Number of mounted maps per probe address that currently use it. */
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

export function getExternalBaseProbeStatus(probeUrl?: string | null): ExternalBaseProbeStatus {
  if (!probeUrl) return 'idle'
  return probeEntries.get(probeUrl)?.status ?? 'idle'
}

/**
 * Reachability of the Skadia server itself, which serves the offline base
 * map. Checked only after an external address failed: when the internet is gone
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
 * once an external address answers and no address in use is unreachable.
 */
export function consumeOfflineFallbackToast(): boolean {
  if (fallbackToastShown) return false
  fallbackToastShown = true
  return true
}

/**
 * Whether a map service (WMS) answered. It may draw nothing at the scale of the
 * check and send an error description instead, but work at others.
 */
function mapServiceAnswered(response: Response): boolean {
  const refused =
    response.status === 401 || response.status === 403 || response.status === 429 || response.status >= 500
  if (refused) return false
  const mime = (response.headers.get('content-type') ?? '').split(';')[0].trim().toLowerCase()
  // A no-content success has no image or service description to label.
  if (response.status === 204 && mime === '') return true
  const serviceDescription = mime === 'text/xml' || mime === 'application/xml' || mime === 'application/vnd.ogc.se_xml'
  // An XML exception may describe a scale with no map, not a failed service.
  if (serviceDescription) return response.ok || response.status === 400 || NO_TILE_STATUSES.has(response.status)
  const image = isExpectedProbeContentType('raster', mime)
  return image && (response.ok || NO_TILE_STATUSES.has(response.status))
}

async function fetchProbe(target: ExternalProbeTarget): Promise<'reachable' | 'unreachable'> {
  const controller = new AbortController()
  const timer = setTimeout(
    () => controller.abort(),
    target.kind === 'map_service' ? MAP_SERVICE_PROBE_TIMEOUT_MS : EXTERNAL_BASE_PROBE_TIMEOUT_MS,
  )
  try {
    const response = await fetch(target.url, {
      method: 'GET',
      mode: 'cors',
      cache: 'no-store',
      signal: controller.signal,
    })
    response.body?.cancel?.().catch(() => {})
    if (target.kind === 'map_service') return mapServiceAnswered(response) ? 'reachable' : 'unreachable'
    if (target.kind === 'raster' && NO_TILE_STATUSES.has(response.status)) return 'reachable'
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

/** Failed rechecks in a row before a reachable address counts as unreachable. */
const REACHABLE_FAILURES_TO_FLIP = 2

function browserReportsOffline(): boolean {
  return typeof navigator !== 'undefined' && navigator.onLine === false
}

/**
 * An address answered for the first time or again. It need not be the one that
 * failed: the layer may have got another address since.
 */
function rearmFallbackToast(reachableUrl: string): void {
  const otherFails = [...watchCounts.keys()].some(
    url => url !== reachableUrl && probeEntries.get(url)?.status === 'unreachable',
  )
  if (!otherFails) fallbackToastShown = false
}

function runProbe(entry: ProbeEntry): Promise<'reachable' | 'unreachable'> {
  entry.lastAttemptAt = Date.now()
  const run = fetchProbe(entry.target).then(async result => {
    if (probeEntries.get(entry.target.url) !== entry || entry.promise !== run) return result
    if (result === 'reachable') {
      entry.failStreak = 0
      if (entry.status !== 'reachable') rearmFallbackToast(entry.target.url)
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
      // Publish an unreachable address only together with the own server's
      // status, so maps never switch to an offline map that cannot load.
      await probeOwnOrigin()
      if (probeEntries.get(entry.target.url) !== entry || entry.promise !== run) return result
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
 * Runs a browser reachability check for the address of an external layer.
 * Layers on one host are checked separately: one of them can fail (missing
 * access, server error) while the others work. Concurrent callers with the same
 * address share the in-flight promise, and a settled result is reused. While a
 * map watches the address (watchExternalBaseProbe) it is checked again in the
 * background, so maps follow a connection that drops or comes back.
 */
export function probeExternalBaseLayer(layer: MapLayer, originOverride?: string): Promise<'reachable' | 'unreachable'> {
  const target = resolveExternalProbeTarget(layer, originOverride)
  if (!target) {
    return Promise.resolve('reachable')
  }

  const existing = probeEntries.get(target.url)
  if (existing) {
    if (existing.promise) return existing.promise
    if (existing.status === 'reachable' || existing.status === 'unreachable') {
      return Promise.resolve(existing.status)
    }
  }

  const entry: ProbeEntry = { status: 'pending', promise: null, target, lastAttemptAt: 0, failStreak: 0 }
  probeEntries.set(target.url, entry)
  notify()
  return runProbe(entry)
}

function probeAgain(probeUrl: string, minGapMs: number): void {
  const entry = probeEntries.get(probeUrl)
  if (!entry || entry.promise) return
  if (entry.status !== 'reachable' && entry.status !== 'unreachable') return
  if (Date.now() - entry.lastAttemptAt < minGapMs) return
  void runProbe(entry)
}

/**
 * Probes an unreachable address again when the user explicitly picks that
 * layer. Calls within EXTERNAL_BASE_REPROBE_MIN_GAP_MS of the last attempt
 * are ignored.
 */
export function retryExternalBaseProbe(probeUrl: string | null | undefined): void {
  if (!probeUrl) return
  if (probeEntries.get(probeUrl)?.status !== 'unreachable') return
  probeAgain(probeUrl, EXTERNAL_BASE_REPROBE_MIN_GAP_MS)
}

/** Delay until a watched address is due for its next check. */
function dueAfterMs(entry: ProbeEntry): number {
  if (entry.status === 'unreachable') return EXTERNAL_BASE_REPROBE_INTERVAL_MS
  if (entry.failStreak > 0) return EXTERNAL_BASE_REPROBE_MIN_GAP_MS
  return EXTERNAL_BASE_RECHECK_INTERVAL_MS
}

function pageHidden(): boolean {
  return typeof document !== 'undefined' && document.visibilityState === 'hidden'
}

/**
 * Checks every watched address whose last check is older than its interval.
 * Driven by the age of the last check, not by a timer phase, so mounting
 * and unmounting maps never postpones a check. Skipped while the page is
 * hidden; becoming visible runs it at once.
 */
function checkWatchedAddresses(): void {
  if (pageHidden()) return
  for (const url of watchCounts.keys()) {
    const entry = probeEntries.get(url)
    if (entry) probeAgain(url, dueAfterMs(entry))
  }
  if (ownOriginStatus === 'unreachable' && Date.now() - ownOriginLastAttemptAt >= EXTERNAL_BASE_REPROBE_INTERVAL_MS) {
    void probeOwnOrigin()
  }
}

/** Tick of the background check; each address keeps its own interval. */
const WATCH_TICK_MS = 5_000

/**
 * Registers a mounted map that uses the external base layer with this probe
 * address (ExternalProbeTarget.url). While at least one map watches it, a
 * reachable address is checked again every EXTERNAL_BASE_RECHECK_INTERVAL_MS
 * and an unreachable one every EXTERNAL_BASE_REPROBE_INTERVAL_MS (not while the
 * page is hidden), and at once when the browser reports going offline or
 * online. Returns an idempotent unwatch.
 */
export function watchExternalBaseProbe(probeUrl: string): () => void {
  watchCounts.set(probeUrl, (watchCounts.get(probeUrl) ?? 0) + 1)
  if (tickTimer === null) {
    tickTimer = setInterval(checkWatchedAddresses, WATCH_TICK_MS)
  }
  let active = true
  return () => {
    if (!active) return
    active = false
    const remaining = (watchCounts.get(probeUrl) ?? 1) - 1
    if (remaining > 0) {
      watchCounts.set(probeUrl, remaining)
    } else {
      watchCounts.delete(probeUrl)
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
  for (const url of watchCounts.keys()) {
    if (probeEntries.get(url)?.status === 'reachable') probeAgain(url, EXTERNAL_BASE_REPROBE_MIN_GAP_MS)
  }
}

function onBrowserOnline(): void {
  // Coming back online skips the minimum gap so a short drop does not keep
  // the offline map for a full interval. An address that no map uses any more
  // is forgotten instead; a map that needs it checks it again.
  for (const [url, entry] of probeEntries) {
    if (entry.status !== 'unreachable') continue
    if (watchCounts.has(url)) probeAgain(url, 0)
    else probeEntries.delete(url)
  }
  if (ownOriginStatus === 'unreachable') void probeOwnOrigin()
}

if (typeof window !== 'undefined') {
  window.addEventListener('online', onBrowserOnline)
  window.addEventListener('offline', onBrowserOffline)
}
if (typeof document !== 'undefined') {
  document.addEventListener('visibilitychange', checkWatchedAddresses)
}

/** Resets session-level probe and toast state (test helper only). */
export function resetOfflineFallbackProbeForTests(): void {
  probeEntries.clear()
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
