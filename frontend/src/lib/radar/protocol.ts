import { addProtocol, removeProtocol } from '@/lib/maplibre'
import { isInArea } from '../mapLayerArea'
import type { Camera } from '../mapCamera'
import { shownZoomLevel, TILE_SIZE } from '../tileTemplate'
import { latToWorldY, lngToWorldX, tileAt } from '../webMercator'
import { ByteCache } from './cache'
import { radarTime } from './images'
import { MAX_RADAR_ZOOM, RADAR_BOUNDS } from './projection'
import type { RadarRequest, RadarResponse } from './radar.worker'

const scheme = 'radar'
export const radarTemplate = (key: string) => `${scheme}://{z}/{x}/{y}/${key}`

// The masks belong to the same tiles as the bitmaps, including at a block
// boundary and when a pixel represents more than one cell.
let masks: ByteCache<Uint8Array> | undefined
export function radarUncovered(key: string, { lng, lat, zoom }: Camera): boolean {
  if (!isInArea(RADAR_BOUNDS, lng, lat)) return true
  const z = Math.min(MAX_RADAR_ZOOM, Math.max(0, shownZoomLevel(zoom, TILE_SIZE, true)))
  const { x, y } = tileAt([lng, lat], z)
  const mask = masks?.get(`${scheme}://${z}/${x}/${y}/${key}`)
  if (!mask) return false
  const col = ((Math.floor(lngToWorldX(lng, z)) % TILE_SIZE) + TILE_SIZE) % TILE_SIZE
  const pixel = (Math.floor(latToWorldY(lat, z)) % TILE_SIZE) * TILE_SIZE + col
  return Boolean(mask[pixel >> 3] & (1 << (pixel & 7)))
}

let users = 0
let worker: Worker | undefined
let sequence = 0
const waiting = new Map<number, (result: RadarResponse) => void>()

function stop() {
  worker?.terminate()
  worker = undefined
  for (const [id, finish] of waiting) finish({ id, failed: true })
}

function start() {
  const instance = new Worker(new URL('./radar.worker.ts', import.meta.url), { type: 'module' })
  instance.onmessage = ({ data }: MessageEvent<RadarResponse>) => {
    const finish = waiting.get(data.id)
    if (finish) finish(data)
    else if ('image' in data) data.image.close()
  }
  instance.onerror = instance.onmessageerror = stop
  return instance
}

async function request({ url }: { url: string }, { signal }: AbortController) {
  signal.throwIfAborted()
  const [, z, x, y, key] = /^radar:\/\/(\d+)\/(\d+)\/(\d+)\/(.+)$/.exec(url) ?? []
  if (!users || !key || !radarTime(key)) throw new Error('Invalid radar address')
  worker ??= start()
  const instance = worker
  const id = ++sequence
  return new Promise<{ data: ImageBitmap }>((resolve, reject) => {
    const cancel = () => {
      waiting.delete(id)
      instance.postMessage({ id, cancel: true } satisfies RadarRequest)
      reject(signal.reason)
    }
    waiting.set(id, result => {
      signal.removeEventListener('abort', cancel)
      waiting.delete(id)
      if ('failed' in result) return reject(new Error('Radar tile unavailable'))
      masks?.put(url, result.mask, result.mask.byteLength)
      resolve({ data: result.image })
    })
    signal.addEventListener('abort', cancel, { once: true })
    instance.postMessage({ id, key, tile: { z: +z, x: +x, y: +y } } satisfies RadarRequest)
  })
}

/** Only an active overlay can start a worker or ask it for tiles. */
export function enableRadar() {
  if (++users === 1) {
    masks = new ByteCache(4 * 1024 * 1024)
    addProtocol(scheme, request)
  }
  return () => {
    if (--users) return
    removeProtocol(scheme)
    stop()
    masks = undefined
  }
}
