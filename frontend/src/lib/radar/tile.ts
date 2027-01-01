import { TILE_SIZE } from '../tileTemplate'
import { MISSING } from './composite'
import { type Footprint, visitRuns } from './projection'

/** In decreasing dBZ, followed by the two states without visible echoes. */
export const ECHO_COLOURS = [
  { from: 55, rgba: [147, 35, 177, 255] },
  { from: 45, rgba: [221, 46, 53, 255] },
  { from: 35, rgba: [255, 148, 30, 255] },
  { from: 30, rgba: [255, 218, 49, 255] },
  { from: 25, rgba: [29, 170, 113, 255] },
  { from: 20, rgba: [21, 117, 209, 255] },
  { from: 7, rgba: [91, 174, 237, 127] },
] as const
const CLEAR = [0, 0, 0, 0]
export const NO_DATA = [126, 126, 126, 92]

export function colour(values: Float32Array) {
  const rgba = new Uint8ClampedArray(values.length * 4)
  for (let i = 0; i < values.length; i++) {
    const value = values[i]
    if (value === MISSING) rgba.set(NO_DATA, i * 4)
    else if (value >= 7) rgba.set(ECHO_COLOURS.find(c => value >= c.from)?.rgba ?? CLEAR, i * 4)
  }
  return rgba
}

/** Preserve coverage even if every covered cell contains only the undetect marker. */
export async function strongest({ runs }: Footprint, load: (index: number) => Promise<Float32Array>) {
  const pixels = new Float32Array(TILE_SIZE * TILE_SIZE).fill(MISSING)
  await Promise.all(
    Array.from(runs, async ([index, spans]) => {
      const block = await load(index)
      visitRuns(spans, (pixel, start, end) => {
        let best = pixels[pixel]
        for (let j = start; j < end; j++) {
          const sample = block[j]
          if (sample === MISSING) continue
          if (best === MISSING || sample > best || Number.isNaN(best)) best = sample
        }
        pixels[pixel] = best
      })
    }),
  )
  return pixels
}
