import { File as LocalFile } from 'node:buffer'
import { describe, expect, it, vi } from 'vitest'
import { gpxDrawing } from './drawing'
import { parseGpx } from './parse'
import { limits } from './preview'
import samples from './samples.json'
import { checkLimit } from './lines'

const file = (text: string | Uint8Array<ArrayBuffer>, name = 'example.GpX') =>
  new LocalFile([text], name) as unknown as File
const gpx = (body: string) => '<gpx version="1.1">' + body + '</gpx>'
const point = (lon: number, elevation?: string) =>
  `<trkpt lon="${lon}" lat="0">${elevation === undefined ? '' : '<ele>' + elevation + '</ele>'}</trkpt>`
const segment = (...points: string[]) => '<trkseg>' + points.join('') + '</trkseg>'
const marker = '<wpt lat="0" lon="0"/>'
const route = '<rte><rtept lat="0" lon="0"/><rtept lat="0" lon="1"/></rte>'
async function read(xml: string) {
  const result = await parseGpx(file(xml))
  if ('error' in result) throw new Error(result.error)
  return result.preview
}

describe('local GPX contents', () => {
  it('keeps alternatives, joins touching sections once and retains a return to the start', async () => {
    const preview = await read(
      gpx(`<metadata><name>Test</name></metadata>
      ${route}<trk><name>A &amp; B</name><type>running</type>
        ${segment(point(0, '0'), point(1), point(1, '-5'))}
        ${segment(point(1, '20'), point(2, 'NaN'), point(0))}
        ${segment(point(0.000001), point(1))}
      </trk><trk>${segment(point(1), point(2))}</trk>
      <wpt lat="2" lon="3"><name><![CDATA[<free>]]></name></wpt>`),
    )
    expect(preview.metadataName).toBe('Test')
    expect(preview.lines.map(l => [l.kind, l.source, l.part, l.parts])).toEqual([
      ['rte', 1, 1, 1],
      ['trk', 2, 1, 2],
      ['trk', 2, 2, 2],
      ['trk', 3, 1, 1],
    ])
    expect(preview.lines[1]).toMatchObject({
      name: 'A & B',
      type: 'running',
      coordinates: [
        [0, 0],
        [1, 0],
        [2, 0],
        [0, 0],
      ],
    })
    expect(preview.lines[1].profile.map(p => p.ele_m)).toEqual([0, -5, null, null])
    expect(preview.lines[1].distanceM).toBeCloseTo((4 * Math.PI * 6371000) / 180, 4)
    expect(preview.lines.every(l => l.profile[0].dist_m === 0)).toBe(true)
    expect(preview.waypoints).toEqual([{ name: '<free>', coordinates: [3, 2] }])
    expect(preview.notices).toEqual([{ kind: 'trk', source: 2, segment: 2, reason: 'elevation', count: 1 }])
  })
  it('accepts namespaced and prefixed elements only in their direct GPX context', async () => {
    const xml =
      '<g:gpx version="1.0" xmlns:g="http://www.topografix.com/GPX/1/0" xmlns:x="urn:other"><g:name>Label</g:name><g:extensions><g:wpt lon="3" lat="4"/></g:extensions><x:wpt lat="1" lon="2"/><g:wpt lat="1" lon="180"><g:time>private</g:time><g:name>valid</g:name></g:wpt></g:gpx>'
    const preview = await read(xml)
    expect(preview).toEqual({
      metadataName: 'Label',
      lines: [],
      waypoints: [{ coordinates: [-180, 1], name: 'valid' }],
      notices: [],
    })
    const parts = segment(point(179), point(180)) + segment(point(-180, '0'), point(-179))
    const result = await read(
      '<gpx version="1.1" xmlns="http://www.topografix.com/GPX/1/1"><trk>' + parts + '</trk></gpx>',
    )
    const drawing = gpxDrawing(result)
    expect(drawing.bounds).toEqual([179, 0, 181, 0])
    expect(drawing.lines[0].coordinates).toEqual([
      [179, 0],
      [180, 0],
      [181, 0],
    ])
    expect(gpxDrawing(preview).bounds).toEqual([-180, 1, -180, 1])
    expect(result.lines[0].coordinates).toEqual([
      [179, 0],
      [-180, 0],
      [-179, 0],
    ])
    expect(result.lines[0].profile[1].ele_m).toBe(0)
  })
  it('invalid, empty and degenerate segments interrupt continuity', async () => {
    const valid = segment(point(1), point(2))
    const back = segment(point(2), point(1))
    const xml = gpx(
      '<trk>' +
        valid +
        segment() +
        back +
        segment(point(1), point(1)) +
        valid +
        segment(point(2), point(181)) +
        back +
        '</trk><wpt lat="85.0512" lon="1"/><rte><rtept lat="" lon="0"/></rte>',
    )
    const result = await read(xml)
    expect(result.lines).toHaveLength(4)
    expect(result.notices.map(n => n.reason)).toEqual(['empty', 'empty', 'coordinate', 'latitude', 'coordinate'])
    expect(result.waypoints).toEqual([])
  })
  it('retains the connected neighbour of a segment whose distance cannot be represented', async () => {
    const result = await read(
      gpx('<trk>' + segment(point(0), point(1e-200)) + segment(point(1e-200), point(1)) + '</trk>'),
    )
    expect(result.notices).toEqual([{ kind: 'trk', source: 1, segment: 1, reason: 'distance', count: 1 }])
    expect(result.lines.map(line => line.coordinates)).toEqual([
      [
        [1e-200, 0],
        [1, 0],
      ],
    ])
  })
  it('reports the segment with the unrepresentable distance and keeps independent runs', async () => {
    const result = await read(gpx('<trk>' + segment(point(0), point(1e-200)) + segment(point(1), point(2)) + '</trk>'))
    expect(result.notices).toEqual([{ kind: 'trk', source: 1, segment: 1, reason: 'distance', count: 1 }])
    expect(result.lines).toHaveLength(1)
  })
  it('bounds labels in Unicode code points and decodes across chunk boundaries', async () => {
    const prefix = '<gpx version="1.1"><wpt lat="0" lon="0"><name>'
    const result = await read(prefix.padEnd(65535) + '🎒'.repeat(201) + '</name></wpt></gpx>')
    expect(result.waypoints[0].name).toBe('🎒'.repeat(199) + '…')
  })
  it.each([
    [gpx(marker) + '<more/>', 'xml'],
    [gpx(marker + '<broken>'), 'xml'],
    ['<!DOCTYPE gpx>' + gpx(marker), 'doctype'],
    ['<?xml version="1.0" encoding="latin1"?>' + gpx(marker), 'encoding'],
    ['<gpx version="1.1" xmlns="urn:other">' + marker + '</gpx>', 'format'],
    ['<not-gpx/>', 'format'],
    [gpx('<wpt lat="0x1" lon="0"/>'), 'empty'],
    [gpx('<trk>' + segment(point(0), point(1e-200)) + '</trk>'), 'empty'],
  ])('rejects invalid input without returning parser text (%#)', async (xml, error) => {
    const result = await parseGpx(file(xml))
    expect(result).toMatchObject({ error })
    expect(result).not.toHaveProperty('preview')
    expect(JSON.stringify(result)).not.toContain('<')
  })
  it('requires UTF-8 bytes and a single uncompressed GPX file', async () => {
    expect(await parseGpx(file(new Uint8Array([0xff])))).toEqual({ error: 'encoding' })
    expect(await parseGpx(file(gpx(marker), 'test.gpx.gz'))).toEqual({ error: 'file' })
  })
})

// The server reads the same samples, see ReadGPXFile in services/api/internal/routing.
describe('samples shared with the server', () => {
  it.each(samples)('$name', async ({ xml, error, lines }) => {
    const result = await parseGpx(file(xml))
    if ('error' in result) return expect(result.error).toBe(error)
    expect(error).toBeUndefined()
    expect(
      result.preview.lines.map(({ kind, source, part, parts, name, type, coordinates, profile }) => ({
        kind,
        source,
        part,
        parts,
        name,
        type,
        // A negative zero is the same place.
        coordinates: coordinates.map(([lng, lat]) => [lng + 0, lat + 0]),
        heights: profile.map(p => (p.ele_m === null ? null : p.ele_m + 0)),
      })),
    ).toEqual(lines)
  })
})

describe('inclusive limits', () => {
  it('checks size before touching the file', async () => {
    const slice = vi.fn()
    expect(await parseGpx({ name: 'file.gpx', size: limits.bytes + 1, slice } as unknown as File)).toEqual({
      error: 'bytes',
    })
    expect(slice).not.toHaveBeenCalled()
    expect((await read(gpx(marker).padEnd(limits.bytes))).waypoints).toHaveLength(1)
  })
  it('counts unusable and repeated samples before normalization', async () => {
    const start = '<trk><trkseg>' + '<trkpt lat="0" lon="1"/>'.repeat(limits.points - 2)
    const end = '</trkseg></trk>' + marker
    expect((await read(gpx(start + point(2) + end))).lines[0].coordinates).toHaveLength(2)
    expect(await parseGpx(file(gpx(start + '<trkpt/>' + point(2) + end)))).toEqual({ error: 'points' })
  })
  it.each([
    ['waypoints', '<wpt/>', limits.waypoints - 1],
    ['parts', '<trk><trkseg/></trk>', limits.parts / 2],
  ] as const)('counts discarded %s', async (error, fragment, n) => {
    const body = marker + fragment.repeat(n)
    expect((await read(gpx(body))).waypoints).toHaveLength(1)
    expect(await parseGpx(file(gpx(body + fragment)))).toEqual({ error })
  })
  it('counts ignored element nesting and sums alternative lengths before returning', async () => {
    const deep = (n: number) => gpx(marker + '<x>'.repeat(n) + '</x>'.repeat(n))
    expect((await read(deep(63))).waypoints).toHaveLength(1)
    expect(await parseGpx(file(deep(64)))).toEqual({ error: 'depth' })
    const long = '<trk>' + segment(...Array.from({ length: 27 }, (_, i) => point((i % 2) * 179))) + '</trk>'
    expect((await read(gpx(long))).lines).toHaveLength(1)
    expect(await parseGpx(file(gpx(long + long)))).toEqual({ error: 'distanceM' })
    expect(() => checkLimit('distanceM', 1e9)).not.toThrow()
    expect(() => checkLimit('distanceM', 1e9 + 0.001)).toThrow()
  })
})
