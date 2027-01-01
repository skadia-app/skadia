import { deflateSync } from 'node:zlib'

// A small two-directory TIFF. Each level changes values at the horizontal
// and vertical seams nearest the middle of the grid.
export function compositeFixture(citation = 'unknown', extraTag?: number, extraMetadata = '') {
  const header = new Uint8Array(16384)
  const view = new DataView(header.buffer)
  const u16 = (p: number, n: number) => view.setUint16(p, n, true)
  const u32 = (p: number, n: number) => view.setUint32(p, n, true)
  u32(0, 0x002a4949)
  u32(4, 8)
  const parts: Uint8Array[] = [header]
  let data = 1024,
    offset = header.length
  const positions = new Map<number, number>()
  function write(start: number, half: boolean) {
    let count = 0
    function add(tag: number, type: number, values: number[]) {
      const entry = start + 2 + count++ * 12
      u16(entry, tag)
      u16(entry + 2, type)
      u32(entry + 4, values.length)
      const width = type === 2 ? 1 : type === 3 ? 2 : type === 4 ? 4 : 8
      const length = values.length * width
      let p = entry + 8
      if (length > 4) {
        u32(p, data)
        p = data
        data += length
      }
      if (!half) positions.set(tag, p)
      for (const value of values) {
        if (width === 1) view.setUint8(p, value)
        if (width === 2) u16(p, value)
        if (width === 4) u32(p, value)
        if (width === 8) view.setFloat64(p, value, true)
        p += width
      }
    }
    function text(tag: number, value: string) {
      add(tag, 2, [...new TextEncoder().encode(value), 0])
    }
    if (half) add(254, 4, [1])
    add(256, 3, [half ? 1900 : 3800])
    add(257, 3, [half ? 2200 : 4400])
    add(258, 3, [32, 32])
    add(259, 3, [8])
    add(262, 3, [1])
    add(277, 3, [2])
    add(284, 3, [1])
    add(317, 3, [1])
    add(322, 3, [512])
    add(323, 3, [512])
    const blocks = (half ? [12, 27, 16, 31] : [21, 40, 25, 44]).map(value => {
      const raw = new Float32Array(512 * 512 * 2).fill(99)
      for (let i = 0; i < raw.length; i += 2) raw[i] = value
      return deflateSync(new Uint8Array(raw.buffer))
    })
    const starts = [],
      lengths = []
    for (let i = 0; i < (half ? 20 : 72); i++) {
      const columns = half ? 4 : 8
      const south = Math.floor(i / columns) >= (half ? 3 : 6)
      const block = blocks[(south ? 2 : 0) + (i % columns < columns / 2 ? 0 : 1)]
      starts.push(offset)
      lengths.push(block.length)
      offset += block.length
      parts.push(block)
    }
    add(324, 4, starts)
    add(325, 4, lengths)
    add(338, 3, [0])
    add(339, 3, [3, 3])
    if (extraTag) add(extraTag, 3, [2])
    if (!half) {
      add(33550, 12, [1000, 1000, 0])
      add(33922, 12, [0, 0, 0, -0.0005, 0, 0])
      const keys = [
        1, 1, 0, 19, 1024, 0, 1, 1, 1025, 0, 1, 1, 1026, 34737, 8, 0, 2048, 0, 1, 32767, 2049, 34737, 81, 8, 2050, 0, 1,
        32767, 2054, 0, 1, 9102, 2056, 0, 1, 7030, 2057, 34736, 1, 5, 2059, 34736, 1, 4, 2061, 34736, 1, 6, 3072, 0, 1,
        32767, 3074, 0, 1, 32767, 3075, 0, 1, 10, 3076, 0, 1, 9001, 3082, 34736, 1, 2, 3083, 34736, 1, 3, 3088, 34736,
        1, 1, 3089, 34736, 1, 0,
      ]
      keys[14] = citation.length + 1
      keys[23] = keys[14]
      add(34735, 3, keys)
      add(34736, 12, [55, 10, 1950000, -2100000, 298.257223563, 6378137, 0])
      text(34737, citation + '|' + 'x'.repeat(80) + '|')
      text(
        42112,
        '<GDALMetadata><Item name="product">MAX</Item><Item name="DESCRIPTION" sample="0">DBZH</Item><Item name="undetect" sample="0">nan</Item><Item name="_FillValue" sample="0">-9999000</Item>' +
          extraMetadata +
          '</GDALMetadata>',
      )
    }
    text(42113, '-9999000')
    u16(start, count)
    u32(start + 2 + 12 * count, half ? 0 : 512)
  }
  write(512, true)
  write(8, false)
  const bytes = new Uint8Array(offset)
  let at = 0
  for (const part of parts) {
    bytes.set(part, at)
    at += part.length
  }
  return { bytes, positions }
}
