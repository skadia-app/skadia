import { deflateSync } from 'node:zlib'
import { afterEach, expect, it, vi } from 'vitest'
import { compositeFixture } from './__tests__/fixture'
import { decodeBlock, HEADER_BYTES, MISSING, readHeader } from './composite'
import * as projection from './projection'
import { BlockRuns, footprint, project, scanPixel, visitRuns } from './projection'
import { RadarReader, readRange } from './reader'
import { colour, NO_DATA, strongest } from './tile'

const key = ['2031/01/01/OPERA/COMP/OPERA', '20310101T0000', '0', 'DBZH.tiff'].join('@')
const signal = new AbortController().signal
const { bytes, positions } = compositeFixture()
const header = bytes.slice(0, HEADER_BYTES)
afterEach(() => vi.unstubAllGlobals())

function mockRanges() {
  const fetch = vi.fn(async (_url: string, { headers }: { headers: Record<string, string> }) => {
    const [, from, to] = /^bytes=(\d+)-(\d+)$/.exec(headers.Range)!
    return new Response(bytes.slice(+from, +to + 1), { status: 206 })
  })
  vi.stubGlobal('fetch', fetch)
  return fetch
}

it.each([
  { z: 6, x: 34, y: 22, seam: 180, south: [40, 44, 44], expected: [21, 21, 21, 40, 40] },
  { z: 5, x: 17, y: 11, seam: 90, south: [27, 31, 31], expected: [12, 27, 27] },
])('takes the stronger echo across both block seams at z$z', async ({ z, x, y, seam, south, expected }) => {
  const fetch = mockRanges()
  const reader = new RadarReader()
  const tile = () => reader.tile(key, { z, x, y }, signal)
  const [values, other] = await Promise.all([tile(), tile()])
  expect([...values.slice(0, expected.length)]).toEqual(expected)
  expect(other[0]).toBe(expected[0])
  // The left edge crosses 3072 km south of the grid origin inside this pixel.
  expect([seam - 1, seam, seam + 1].map(row => values[row * 256])).toEqual(south)
  await tile()
  expect(fetch).toHaveBeenCalledTimes(5)
  expect(new Set(fetch.mock.calls.map(([, init]) => init.headers.Range)).size).toBe(5)
})

it('replays validated compressed ranges after their decoded blocks were evicted', async () => {
  const fetch = mockRanges()
  const reader = new RadarReader()
  // Six images with four blocks each exceed the decoded byte limit.
  for (let pass = 0; pass < 2; pass++) {
    for (let i = 0; i < 6; i++) {
      const image = key.replace('T0000', 'T00' + String(i * 5).padStart(2, '0'))
      const values = await reader.tile(image, { z: 6, x: 34, y: 22 }, signal)
      expect(values[0]).toBe(21)
    }
    expect(fetch).toHaveBeenCalledTimes(30)
  }
})

it('keeps all footprints of a 2560 x 1440 viewport at the z6 boundary', async () => {
  mockRanges()
  // One of the largest at this zoom stands for all 16 x 9, because planning each of them takes seconds.
  const { byteLength } = footprint({ z: 6, x: 30, y: 24 })
  expect(byteLength).toBeGreaterThan(800 * 1024)
  const plan = vi.spyOn(projection, 'footprint').mockReturnValue({ scale: 1, runs: new Map(), byteLength })
  try {
    const reader = new RadarReader()
    const tiles = Array.from({ length: 16 * 9 }, (_, i) => ({ z: 6, x: 25 + (i % 16), y: 17 + Math.floor(i / 16) }))
    for (const image of [key, key.replace('T0000', 'T0005')]) {
      await Promise.all(tiles.map(tile => reader.tile(image, tile, signal)))
      expect(plan).toHaveBeenCalledTimes(tiles.length)
    }
  } finally {
    plan.mockRestore()
  }
})

it('packs consecutive runs, row gaps, full rows and the last cell losslessly', () => {
  const block = new BlockRuns()
  block.append(0, 0, 512)
  block.append(0, 512, 1)
  block.append(30, 513, 50)
  block.append(61, 520, 3)
  block.append(65535, 262143, 1)
  const runs: number[][] = []
  visitRuns(block.pack(), (...run) => runs.push(run))
  expect(runs).toEqual([
    [0, 0, 512],
    [0, 512, 513],
    [30, 513, 563],
    [61, 520, 523],
    [65535, 262143, 262144],
  ])
})

// Independent ellipsoidal LAEA reference points in kilometres from the top left.
it.each([
  [10, 70, 1950, 433.254229675],
  [10, 38, 1950, 3983.111038949],
  [30, 52, 3303.495180173, 2240.597154664],
  [-10, 48, 476.444152918, 2670.587420583],
])('matches the projected coordinates of %i, %i on both grids', (lng, lat, x, y) => {
  for (const scale of [1, 2] as const) {
    const point = project(lng, lat, scale)
    expect(point.x).toBeCloseTo(x / scale, 6)
    expect(point.y).toBeCloseTo(y / scale, 6)
  }
})

it('projects the origin, clips tilted edges and keeps the antipode out of the grid', () => {
  expect(project(10, 55, 1).x).toBeCloseTo(1950)
  expect(project(10, 55, 2).y).toBeCloseTo(1050)
  const rows: number[][] = []
  scanPixel(
    [
      { x: 2, y: 0 },
      { x: 4, y: 2 },
      { x: 2, y: 4 },
      { x: 0, y: 2 },
    ],
    1,
    (...run) => rows.push(run),
  )
  expect(rows).toEqual([
    [0, 1, 3],
    [1, 0, 4],
    [2, 0, 4],
    [3, 1, 3],
  ])
  expect(footprint({ z: 1, x: 0, y: 1 }).runs.size).toBe(0)
})

it('separates missing from undetected, weak and stronger echoes, independent of block order', async () => {
  const block = new BlockRuns()
  for (let i = 0; i < 3; i++) block.append(i, i, 1)
  const runs = new Map([
    [0, block.pack()],
    [1, block.pack()],
  ])
  for (const order of [0, 1]) {
    const values = await strongest(
      { scale: 1, runs, byteLength: 24 },
      async i => new Float32Array(i === order ? [NaN, NaN, 40] : [MISSING, 7, 30]),
    )
    expect([...values.slice(0, 4)]).toEqual([NaN, 7, 40, MISSING])
  }
  const pixels = colour(new Float32Array([MISSING, NaN, 6.5, 7, 20]))
  expect([...pixels.slice(0, 4)]).toEqual(NO_DATA)
  expect([...pixels.slice(4, 12)]).toEqual(Array(8).fill(0))
  expect(pixels[15]).toBeGreaterThan(0)
  expect(pixels[19]).toBeGreaterThan(pixels[15])
})

it('accepts longer citations and unrelated metadata, but rejects changed sample interpretation', () => {
  const extra = compositeFixture('extended projection citation', 65000)
  expect(readHeader(extra.bytes.slice(0, HEADER_BYTES))[1]).toHaveLength(72)
  const bad = extra.bytes.slice(0, HEADER_BYTES)
  const view = new DataView(bad.buffer)
  const tag = extra.positions.get(65000)! - 8
  for (const number of [274, 34264]) {
    view.setUint16(tag, number, true)
    expect(() => readHeader(bad)).toThrow()
  }
  const scaled = compositeFixture('unknown', undefined, '<Item name="SCALE" sample="0">2</Item>')
  expect(() => readHeader(scaled.bytes.slice(0, HEADER_BYTES))).toThrow()
})

it('rejects changed layout, grid, projection, product, markers and unbounded offsets or sizes', () => {
  expect(readHeader(header)[2]).toHaveLength(20)
  for (const tag of [
    256, 257, 258, 259, 262, 277, 284, 317, 322, 323, 324, 325, 339, 33550, 33922, 34735, 34736, 42112, 42113,
  ]) {
    const bad = header.slice()
    new DataView(bad.buffer).setUint32(
      positions.get(tag)! + ([33550, 33922, 34736].includes(tag) ? 4 : 0),
      0xffffffff,
      true,
    )
    expect(() => readHeader(bad), String(tag)).toThrow()
  }
  expect(() => readHeader(header.slice(1))).toThrow()
  const badCount = header.slice()
  new DataView(badCount.buffer).setUint32(8 + 2 + 4, 0xffffffff, true)
  expect(() => readHeader(badCount)).toThrow()
})

it('rejects malformed, short and expanding DEFLATE streams', async () => {
  for (const data of [
    new Uint8Array(3),
    deflateSync(new Uint8Array(3)),
    deflateSync(new Uint8Array(512 * 512 * 8 + 1)),
  ])
    await expect(decodeBlock(data)).rejects.toThrow()
})

it('rejects full files, truncated, shifted and overlong responses', async () => {
  for (const [status, length, range] of [
    [200, 2, ''],
    [206, 1, ''],
    [206, 2, 'bytes 1-2/10'],
    [206, 3, ''],
  ] as const) {
    vi.stubGlobal(
      'fetch',
      async () => new Response(new Uint8Array(length), { status, headers: range ? { 'content-range': range } : {} }),
    )
    await expect(readRange(key, { offset: 0, length: 2 }, signal)).rejects.toThrow()
  }
})
