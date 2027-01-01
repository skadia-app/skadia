import { TILE_SIZE, type TileCoordinate } from '../tileTemplate'
import { RadarReader } from './reader'
import { colour } from './tile'

export type RadarRequest = { id: number; key: string; tile: TileCoordinate } | { id: number; cancel: true }
export type RadarResponse = { id: number; image: ImageBitmap; mask: Uint8Array } | { id: number; failed: true }

const reader = new RadarReader()
const active = new Map<number, AbortController>()

self.onmessage = async ({ data }: MessageEvent<RadarRequest>) => {
  const { id } = data
  active.get(id)?.abort()
  if ('cancel' in data) return
  const controller = new AbortController()
  active.set(id, controller)
  try {
    const values = await reader.tile(data.key, data.tile, controller.signal)
    controller.signal.throwIfAborted()
    const mask = new Uint8Array(values.length / 8)
    const image = await createImageBitmap(new ImageData(colour(values, mask), TILE_SIZE, TILE_SIZE))
    if (controller.signal.aborted) image.close()
    else self.postMessage({ id, image, mask } satisfies RadarResponse, { transfer: [image, mask.buffer] })
  } catch {
    if (!controller.signal.aborted) self.postMessage({ id, failed: true } satisfies RadarResponse)
  } finally {
    if (active.get(id) === controller) active.delete(id)
  }
}
