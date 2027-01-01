import { SaxesParser } from 'saxes'

export const BLOCK = 512
export const HEADER_BYTES = 16384
export const MISSING = -9999000
export const GRID = {
  width: 3800,
  height: 4400,
  metres: 1000,
  latitude: 55,
  longitude: 10,
  east: 1950000,
  north: -2100000,
  radius: 6378137,
  inverseFlattening: 298.257223563,
}
export type Scale = 1 | 2
export interface ByteRange {
  offset: number
  length: number
}
const RAW_BYTES = BLOCK * BLOCK * 8

function check(valid: boolean): asserts valid {
  if (!valid) throw new Error('Invalid radar composite')
}

// Only the little-endian classic TIFF directory types used in these composites.
const SHORT = 3,
  LONG = 4,
  ASCII = 2,
  DOUBLE = 12

function directory(view: DataView, at: number) {
  const count = view.getUint16(at, true)
  check(at + 6 + count * 12 <= view.byteLength)
  const entries = new Map<number, number>()
  for (let i = 0; i < count; i++) {
    const pos = at + 2 + i * 12
    const tag = view.getUint16(pos, true)
    check(!entries.has(tag))
    entries.set(tag, pos)
  }
  function field(tag: number, type: number, length?: number) {
    const pos = entries.get(tag)
    check(pos !== undefined && view.getUint16(pos + 2, true) === type)
    entries.delete(tag)
    const size = view.getUint32(pos + 4, true)
    check(size > 0 && (length === undefined || size === length))
    const bytes = size * (type === ASCII ? 1 : type === SHORT ? 2 : type === LONG ? 4 : 8)
    const start = bytes <= 4 ? pos + 8 : view.getUint32(pos + 8, true)
    check(start + bytes <= view.byteLength)
    return { start, size }
  }
  function numbers(tag: number, type: number, length: number) {
    const { start } = field(tag, type, length)
    return Array.from({ length }, (_, i) => {
      if (type === SHORT) return view.getUint16(start + 2 * i, true)
      if (type === LONG) return view.getUint32(start + 4 * i, true)
      return view.getFloat64(start + 8 * i, true)
    })
  }
  function expect(tag: number, type: number, values: number[], epsilon = 0) {
    const actual = numbers(tag, type, values.length)
    check(values.every((v, i) => Math.abs(actual[i] - v) <= epsilon))
  }
  function text(tag: number) {
    const { start, size } = field(tag, ASCII)
    check(view.getUint8(start + size - 1) === 0)
    return new TextDecoder().decode(new Uint8Array(view.buffer, view.byteOffset + start, size - 1))
  }
  return { expect, numbers, text, entries, next: view.getUint32(at + 2 + count * 12, true) }
}

function metadata(xml: string) {
  const parser = new SaxesParser()
  const items = new Map<string, string>()
  let depth = 0,
    key = '',
    value = ''
  parser.on('doctype', () => check(false))
  parser.on('opentag', ({ name, attributes }) => {
    depth++
    check(depth === 1 ? name === 'GDALMetadata' : depth === 2 && name === 'Item')
    if (attributes.sample === '0') check(attributes.role !== 'scale' && attributes.role !== 'offset')
    key = [attributes.sample, attributes.name].join('/')
    value = ''
  })
  parser.on('text', part => {
    value += part
  })
  parser.on('closetag', () => {
    if (depth-- === 2) {
      check(!items.has(key))
      items.set(key, value)
    }
  })
  parser.write(xml).close()
  check(items.get('/product') === 'MAX' && items.get('0/DESCRIPTION') === 'DBZH')
  check(items.get('0/undetect') === 'nan' && Number(items.get('0/_FillValue')) === MISSING)
  check(!items.has('0/SCALE') && !items.has('0/OFFSET'))
  return { license: items.get('/license'), nodes: items.get('/nodes') }
}

function geography(dir: ReturnType<typeof directory>) {
  const { metres, latitude, longitude, east, north, inverseFlattening, radius } = GRID
  dir.expect(33550, DOUBLE, [metres, metres, 0], 1e-6)
  dir.expect(33922, DOUBLE, [0, 0, 0, 0, 0, 0], 0.001)
  // Projected, pixel-is-area, WGS84 ellipsoid, Lambert azimuthal equal area,
  // metres. Each key names either a literal or its slot in the parameter array.
  const keys = dir.numbers(34735, SHORT, 4 + 19 * 4)
  const citations = dir.text(34737)
  // Citation lengths and offsets describe free text, not the projection.
  for (const index of [14, 22]) {
    check(keys[index] > 0 && keys[index] + keys[index + 1] <= citations.length)
    keys[index] = 0
    keys[index + 1] = 0
  }
  const expected = [
    1, 1, 0, 19, 1024, 0, 1, 1, 1025, 0, 1, 1, 1026, 34737, 0, 0, 2048, 0, 1, 32767, 2049, 34737, 0, 0, 2050, 0, 1,
    32767, 2054, 0, 1, 9102, 2056, 0, 1, 7030, 2057, 34736, 1, 5, 2059, 34736, 1, 4, 2061, 34736, 1, 6, 3072, 0, 1,
    32767, 3074, 0, 1, 32767, 3075, 0, 1, 10, 3076, 0, 1, 9001, 3082, 34736, 1, 2, 3083, 34736, 1, 3, 3088, 34736, 1, 1,
    3089, 34736, 1, 0,
  ]
  check(expected.every((value, i) => value === keys[i]))
  dir.expect(34736, DOUBLE, [latitude, longitude, east, north, inverseFlattening, radius, 0], 1e-8)
  return metadata(dir.text(42112))
}

function blocks(dir: ReturnType<typeof directory>, scale: Scale) {
  if (scale === 2) dir.expect(254, LONG, [1])
  const width = GRID.width / scale,
    height = GRID.height / scale
  const fields = new Map([
    [256, [width]],
    [257, [height]],
    [258, [32, 32]],
    [259, [8]],
    [262, [1]],
    [277, [2]],
    [284, [1]],
    [317, [1]],
    [322, [BLOCK]],
    [323, [BLOCK]],
    [338, [0]],
    [339, [3, 3]],
  ])
  for (const [tag, values] of fields) dir.expect(tag, SHORT, values)
  check(Number(dir.text(42113)) === MISSING)
  const count = Math.ceil(width / BLOCK) * Math.ceil(height / BLOCK)
  const offsets = dir.numbers(324, LONG, count)
  const lengths = dir.numbers(325, LONG, count)
  // Other descriptive tags are immaterial. Reject reversed bits, rotated
  // images, masks or an alternative transformation of the grid.
  for (const tag of [266, 274]) if (dir.entries.has(tag)) dir.expect(tag, SHORT, [1])
  if (dir.entries.has(254)) dir.expect(254, LONG, [0])
  for (const tag of [34264, 33550, 33922, 34735, 34736, 42112]) check(!dir.entries.has(tag))
  return offsets.map((offset, i) => ({ offset, length: lengths[i] }))
}

export function readHeader(bytes: Uint8Array) {
  check(bytes.length === HEADER_BYTES)
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength)
  check(view.getUint32(0, true) === 0x002a4949)
  const main = directory(view, view.getUint32(4, true))
  const info = geography(main)
  const full = blocks(main, 1)
  const half = blocks(directory(view, main.next), 2)
  let end = HEADER_BYTES
  for (const { offset, length } of [...half, ...full]) {
    check(offset >= end && length > 0 && length <= RAW_BYTES + 4096 && offset + length <= 256 * 1024 * 1024)
    end = offset + length
  }
  return { 1: full, 2: half, ...info }
}

/** Bound both the HTTP body and the decompressed bytes, even without a length header. */
export async function readExact(stream: ReadableStream<Uint8Array>, length: number) {
  const reader = stream.getReader()
  const bytes = new Uint8Array(length)
  let at = 0
  for (;;) {
    const { done, value } = await reader.read()
    if (done) break
    if (at + value.length > length) {
      await reader.cancel()
      throw new Error('Oversize radar data')
    }
    bytes.set(value, at)
    at += value.length
  }
  check(at === length)
  return bytes
}

export async function decodeBlock(bytes: Uint8Array<ArrayBuffer>) {
  // A decompressor can enqueue all output of one input chunk before the
  // reader gets to enforce the limit. Bound that chunk too.
  let at = 0
  const compressed = new ReadableStream<Uint8Array<ArrayBuffer>>({
    pull(controller) {
      if (at === bytes.length) return controller.close()
      const chunk = bytes.subarray(at, at + 4096)
      controller.enqueue(chunk)
      at += chunk.length
    },
  })
  const raw = await readExact(compressed.pipeThrough(new DecompressionStream('deflate')), RAW_BYTES)
  // Ignore the interleaved quality channel. NaN is a covered cell without an echo.
  const view = new DataView(raw.buffer)
  const values = new Float32Array(BLOCK * BLOCK)
  for (let i = 0; i < values.length; i++) {
    const sample = view.getFloat32(i * 8, true)
    check(Number.isNaN(sample) || (Number.isFinite(sample) && sample >= MISSING))
    values[i] = sample
  }
  return values
}
