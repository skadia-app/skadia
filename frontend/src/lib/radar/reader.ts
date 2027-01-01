import type { TileCoordinate } from '../tileTemplate'
import { ByteCache, SharedReads } from './cache'
import { BLOCK, type ByteRange, decodeBlock, HEADER_BYTES, readExact, readHeader } from './composite'
import { RADAR_STORE, radarTime } from './images'
import { type Footprint, footprint } from './projection'
import { strongest } from './tile'

export async function readRange(key: string, { offset, length }: ByteRange, signal: AbortSignal) {
  if (!radarTime(key)) throw new Error('Invalid radar key')
  const last = offset + length - 1
  const response = await fetch(RADAR_STORE + key, {
    headers: { Range: `bytes=${offset}-${last}` },
    // Keep distinct byte ranges in our own cache. A cached partial response
    // for the same URL need not contain the bytes requested here.
    cache: 'no-store',
    credentials: 'omit',
    referrerPolicy: 'no-referrer',
    redirect: 'error',
    signal: AbortSignal.any([signal, AbortSignal.timeout(15000)]),
  })
  // CORS can hide Content-Range. Never accept a whole-file fallback.
  const range = response.headers.get('content-range')
  const size = response.headers.get('content-length')
  if (
    response.status !== 206 ||
    !response.body ||
    (size !== null && Number(size) !== length) ||
    (range !== null && !range.startsWith(`bytes ${offset}-${last}/`))
  ) {
    await response.body?.cancel()
    throw new Error('Radar range unavailable')
  }
  return readExact(response.body, length)
}

// Bound simultaneous expansion of 2 MiB interleaved blocks, including when
// several map tiles become visible together.
class BlockQueue {
  private active = 0
  private waiting = new Set<() => void>()

  async run(signal: AbortSignal, load: () => Promise<Float32Array>) {
    if (this.active >= 5) {
      await new Promise<void>((resolve, reject) => {
        const cancel = () => {
          this.waiting.delete(start)
          reject(signal.reason)
        }
        const start = () => {
          signal.removeEventListener('abort', cancel)
          this.waiting.delete(start)
          resolve()
        }
        this.waiting.add(start)
        signal.addEventListener('abort', cancel, { once: true })
      })
    } else this.active++
    try {
      signal.throwIfAborted()
      return await load()
    } finally {
      const next = this.waiting.values().next().value
      if (next) next()
      else this.active--
    }
  }
}

const MiB = 1024 * 1024

export class RadarReader {
  // At the raster zoom boundary a tile spans 256 / sqrt(2) CSS pixels.
  // Allow for partial tiles on both edges: 2560 x 1440 needs up to 16 x 9.
  // At about 0.7 MiB per packed tile at z6, leave room for latitude variation.
  private footprints = new ByteCache<Footprint>(128 * MiB)
  private headers = new SharedReads<ReturnType<typeof readHeader>>(MiB)
  private blocks = new SharedReads<Float32Array>(24 * MiB)
  // Retain two hours at up to 4 MiB per observation. This is a ceiling,
  // not a reservation: smaller viewports keep only the ranges they use.
  private compressed = new ByteCache<Uint8Array<ArrayBuffer>>(96 * MiB)
  private queue = new BlockQueue()

  async tile(key: string, tile: TileCoordinate, signal: AbortSignal) {
    signal.throwIfAborted()
    const id = `${tile.z}/${tile.x}/${tile.y}`
    let plan = this.footprints.get(id)
    if (!plan) {
      plan = footprint(tile)
      this.footprints.put(id, plan, plan.byteLength)
    }
    const header = await this.headers.read(key, signal, HEADER_BYTES, async shared =>
      readHeader(await readRange(key, { offset: 0, length: HEADER_BYTES }, shared)),
    )
    const ranges = header[plan.scale]
    const group = new AbortController()
    const needed = AbortSignal.any([signal, group.signal])
    try {
      return await strongest(plan, index => {
        const range = ranges[index]
        const id = `${key}#${range.offset}+${range.length}`
        return this.blocks.read(id, needed, BLOCK * BLOCK * 4, shared =>
          this.queue.run(shared, async () => {
            const cached = this.compressed.get(id)
            if (cached) return decodeBlock(cached)
            const bytes = await readRange(key, range, shared)
            const values = await decodeBlock(bytes)
            shared.throwIfAborted()
            this.compressed.put(id, bytes, bytes.byteLength)
            return values
          }),
        )
      })
    } finally {
      // A failure in any block makes the remaining requests unnecessary here.
      group.abort()
    }
  }
}
