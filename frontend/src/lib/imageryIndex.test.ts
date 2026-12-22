import { afterEach, describe, expect, it, vi } from 'vitest'
import { imagery, imageryIndex, rectangle } from '@/test/imageryIndex'
import { entriesInArea, type ImageryEntry, imageryForm, loadImageryIndex, readImageryIndex } from './imageryIndex'
import type { MapArea } from './mapLayerArea'
import { changedTileTemplateError } from './tileTemplate'

const SHOWN: MapArea = [10, 50, 11, 51]

function read(...features: unknown[]): ImageryEntry[] {
  const entries = readImageryIndex(imageryIndex(...features))
  if (entries === null) throw new Error('no index')
  return entries
}

const localIds = (entries: ImageryEntry[], area: MapArea) => entriesInArea(entries, area).local.map(({ id }) => id)

/** Whether an entry with these properties is offered, next to one that always is. */
const offered = (properties: object) =>
  read(imagery('usual'), imagery('tested', properties)).some(({ id }) => id === 'tested')

afterEach(() => vi.unstubAllGlobals())

describe('entries of the index', () => {
  it('fills the form', () => {
    const [entry] = read(
      imagery(
        'luftbild',
        {
          description: 'Rather\n old',
          start_date: '2019-04',
          end_date: '2021',
          license_url: 'https://example.org/license',
          attribution: { text: 'Amt & Söhne', url: 'https://example.org/' },
          min_zoom: 6,
          max_zoom: 25,
          best: true,
        },
        rectangle(9.5, 49.123456, 12, 52),
      ),
    )
    expect(entry).toMatchObject({
      name: 'Karte luftbild',
      description: 'Rather old',
      category: 'photo',
      years: '2019–2021',
      license: 'https://example.org/license',
      maybeOnlyForOsm: false,
    })
    const form = imageryForm(entry, SHOWN)
    expect(form).toMatchObject({
      name: 'Karte luftbild',
      category: 'aerial',
      role: 'base',
      url_template: 'https://tiles.example.org/luftbild/{z}/{x}/{y}.jpg',
      attribution: '<a href="https://example.org/">Amt &amp; Söhne</a>',
      min_zoom: '6',
      max_zoom: '24',
      tile_size: 256,
      bounds_west: '9.5',
      bounds_south: '49.1234',
      bounds_east: '12',
      bounds_north: '52',
    })
    expect(changedTileTemplateError(form, null)).toBeNull()
  })

  it('reads map services, counts from the bottom and lists of servers', () => {
    const service = 'https://maps.example.org/wms?LAYERS=a&CRS={proj}&WIDTH={width}&HEIGHT={height}&BBOX={bbox}'
    const wms = (projections: string[], url = service) =>
      read(imagery('a', { type: 'wms', url, available_projections: projections, overlay: true }))[0]
    expect(wms(['EPSG:4326', 'EPSG:900913', 'EPSG:3857'])).toMatchObject({
      role: 'overlay',
      template:
        'https://maps.example.org/wms?LAYERS=a&CRS=EPSG:3857&WIDTH={width}&HEIGHT={height}&BBOX={bbox-epsg-3857}',
    })
    expect(wms(['EPSG:900913']).template).toContain('CRS=EPSG:900913&')
    expect(wms(['EPSG:900913'], service.replace('{proj}', 'EPSG:{wkid}')).template).toContain('CRS=EPSG:900913&')
    const [tiles] = read(imagery('a', { url: 'https://{switch:a,b}.example.org/{zoom}/{x}/{-y}.png' }))
    expect(tiles.template).toBe('https://{switch:a,b}.example.org/{z}/{x}/{-y}.png')
  })

  it.each([
    ['http', { url: 'http://tiles.example.org/{zoom}/{x}/{y}.jpg' }],
    ['a missing key', { url: 'https://tiles.example.org/{zoom}/{x}/{y}.jpg?apikey={apikey}' }],
    ['the key of somebody else', { url: 'https://tiles.example.org/{zoom}/{x}/{y}.jpg?a=1&access_token=k' }],
    ['the key of somebody else under another name', { url: 'https://tiles.example.org/{zoom}/{x}/{y}.jpg?api=k' }],
    ['the key of somebody else as a token', { url: 'https://tiles.example.org/{zoom}/{x}/{y}.jpg?tk=k' }],
    ['the key of somebody else in the path', { url: 'https://a.example/token/0a1b2c/{zoom}/{x}/{y}.jpg' }],
    ['an address that is too long', { url: `https://a.example/{zoom}/{x}/{y}.jpg?${'?'.repeat(80_000)}` }],
    ['own headers', { 'custom-http-headers': { 'header-name': 'A', 'header-value': 'b' } }],
    ['another kind of service', { type: 'wms_endpoint' }],
    ['unknown placeholders', { url: 'https://tiles.example.org/{zoom}/{x}/{y}/{time}.jpg' }],
    [
      'another projection',
      { type: 'wms', url: 'https://a.example/?CRS={proj}&BBOX={bbox}', available_projections: ['EPSG:25832'] },
    ],
    ['no projections', { type: 'wms', url: 'https://a.example/?CRS={proj}&BBOX={bbox}' }],
    ['zoom levels beyond the map', { min_zoom: 25, max_zoom: 20 }],
    ['only zoom levels Skadia does not have', { min_zoom: 25, max_zoom: 30 }],
    ['no name', { name: 7 }],
  ])('leaves out entries with %s', (_, properties) => {
    expect(offered(properties)).toBe(false)
    expect(offered({})).toBe(true)
  })

  it.each([
    [true, { permission_osm: 'explicit' }],
    [true, { permission_osm: 'implicit' }],
    [true, { license_url: 'https://wiki.openstreetmap.org/wiki/Example' }],
    [true, { license_url: 'https://example.org/Permission_for_OSM.pdf' }],
    [false, { license_url: 'https://osmlab.github.io/editor-layer-index/sources/example.pdf' }],
    [false, { license_url: 'https://www.openstreetmap.org/copyright', category: 'osmbasedmap' }],
    [false, {}],
  ])('tells whether a permission may be for OpenStreetMap only: %s for %o', (expected, properties) => {
    expect(read(imagery('a', properties))[0].maybeOnlyForOsm).toBe(expected)
  })

  it('takes over the size of the tiles', () => {
    const [entry] = read(imagery('a', { 'tile-size': 512 }))
    expect(imageryForm(entry, SHOWN).tile_size).toBe(512)
  })

  it('takes over only web addresses and known kinds', () => {
    const [entry] = read(
      imagery('a', {
        category: 'new kind',
        license_url: 'javascript:alert(1)',
        attribution: { text: '<img src=x>', url: 'javascript:alert(1)' },
        permission_osm: 'explicit',
        end_date: '2020-01-01',
      }),
    )
    expect(entry).toMatchObject({ category: 'other', license: null, maybeOnlyForOsm: true, years: '2020' })
    expect(imageryForm(entry, SHOWN)).toMatchObject({ attribution: '&lt;img src=x&gt;', bounds_west: '' })
  })

  it.each([
    ['no JSON', '<html>'],
    ['no index', '{"features":{}}'],
    ['nothing usable', imageryIndex({ properties: { id: 'a' } }, null, 7)],
  ])('recognizes a changed index: %s', (_, content) => {
    expect(readImageryIndex(content)).toBeNull()
  })
})

describe('entries for the shown area', () => {
  it('keeps entries whose outline reaches into it', () => {
    const triangle: [number, number][] = [
      [0, 40],
      [20, 40],
      [0, 60],
      [0, 40],
    ]
    // Open to the east, with the shown area in the opening.
    const horseshoe: [number, number][] = [
      [0, 40],
      [20, 40],
      [20, 49],
      [5, 49],
      [5, 52],
      [20, 52],
      [20, 60],
      [0, 60],
      [0, 40],
    ]
    const entries = read(
      imagery('around', {}, rectangle(0, 40, 20, 60)),
      imagery('inside', {}, rectangle(10.4, 50.4, 10.5, 50.5)),
      imagery('beside', {}, rectangle(11.1, 50, 12, 51)),
      imagery('only its box', {}, triangle),
      imagery('open', {}, horseshoe),
      imagery('second part', {}, rectangle(-10, 0, -9, 1), rectangle(10.9, 50.9, 12, 52)),
    )
    expect(localIds(entries, SHOWN)).toEqual(['around', 'inside', 'second part'])
    expect(localIds(entries, [5, 45, 6, 46])).toEqual(['around', 'only its box', 'open'])
  })

  it('lists aerial images first and the whole world apart', () => {
    const local = rectangle(0, 40, 20, 60)
    const entries = read(
      imagery('world'),
      imagery('map', { category: 'map' }, local),
      imagery('old', { end_date: '2010' }, local),
      imagery('new', { end_date: '2022' }, local),
      imagery('best', { best: true }, local),
    )
    expect(localIds(entries, SHOWN)).toEqual(['best', 'new', 'old', 'map'])
    expect(entriesInArea(entries, SHOWN).worldwide.map(({ id }) => id)).toEqual(['world'])
  })

  it('limits the map to the part in the shown area', () => {
    const [entry] = read(imagery('a', {}, rectangle(-60, 0, -50, 5), rectangle(9, 49, 12, 52)))
    expect(imageryForm(entry, SHOWN)).toMatchObject({ bounds_west: '9', bounds_north: '52' })
  })
})

describe('outlines with very many points', () => {
  it('still limit the map', () => {
    const outline = Array.from({ length: 200_000 }, (_, i): [number, number] => {
      const angle = (i / 200_000) * 2 * Math.PI
      return [10.5 + 2 * Math.cos(angle), 50.5 + 2 * Math.sin(angle)]
    })
    const [entry] = read(imagery('a', {}, outline))
    expect(imageryForm(entry, SHOWN)).toMatchObject({ bounds_west: '8.5', bounds_north: '52.5' })
  })
})

describe('loading the index', () => {
  const load = (answer: () => Promise<Response>) => {
    vi.stubGlobal('fetch', answer)
    return loadImageryIndex(new AbortController().signal)
  }

  it('reads the entries', async () => {
    await expect(load(() => Promise.resolve(new Response(imageryIndex(imagery('a')))))).resolves.toHaveLength(1)
  })

  it('stops when it takes too long or is no longer wanted', async () => {
    const wait = (_: string, { signal }: RequestInit) =>
      new Promise<Response>((_resolve, reject) => {
        signal?.addEventListener('abort', () => reject(signal.reason))
      })
    vi.stubGlobal('fetch', wait)
    const timeout = vi.spyOn(AbortSignal, 'timeout').mockReturnValueOnce(AbortSignal.timeout(1))
    await expect(loadImageryIndex(new AbortController().signal)).rejects.toMatchObject({ problem: 'timeout' })
    timeout.mockRestore()
    const controller = new AbortController()
    const stopped = loadImageryIndex(controller.signal)
    controller.abort()
    await expect(stopped).rejects.toMatchObject({ name: 'AbortError' })
  })

  it.each([
    ['changed', () => Promise.resolve(new Response('{}'))],
    ['changed', () => Promise.resolve(new Response(imageryIndex(imagery('a')), { status: 404 }))],
    ['too_large', () => Promise.resolve(new Response('{}', { headers: { 'content-length': '99999999' } }))],
    ['unreachable', () => Promise.reject(new TypeError('Failed to fetch'))],
  ])('says when it is %s', async (problem, answer) => {
    await expect(load(answer)).rejects.toMatchObject({ problem })
  })
})
