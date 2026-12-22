import { describe, expect, it } from 'vitest'
import type { MapLayerRole } from '@/api/mapLayers'
import { tileGrid, tileLayer, tileRequests, tileTemplate, wmts } from '@/test/wmtsService'
import { parseMapService } from './mapService'
import type { MapService } from './serviceCapabilities'
import { changedTileTemplateError } from './tileTemplate'

function read(xml: string, entered = 'https://maps.example.org/wmts'): MapService {
  const result = parseMapService(xml, entered)
  if (!('service' in result)) throw new Error(result.problem.kind)
  return result.service
}

const form = (service: MapService, style = '', role?: MapLayerRole) => {
  const [layer] = service.layers
  expect(layer.problem).toBeNull()
  const filled = service.form([{ layer: 0, style }], role ?? (layer.opaque ? 'base' : 'overlay'))
  if (filled === null) throw new Error('no form')
  expect(changedTileTemplateError(filled, null)).toBeNull()
  return filled
}

const problem = (contents: string, operations?: string) => read(wmts(contents, operations)).layers[0].problem

const levels = (first: number, last: number, name = (zoom: number) => String(zoom)) =>
  Array.from({ length: last - first + 1 }, (_, i) => name(first + i))

const TEMPLATE = tileTemplate(
  'http://tiles.example.org/topo/{Style}/{TileMatrixSet}/{TileMatrix}/{TileRow}/{TileCol}.png',
)

describe('layers of a tile service', () => {
  it('fills the form with an ordinary tile address', () => {
    const service = read(
      wmts(
        tileLayer({
          content: `<ows:WGS84BoundingBox><ows:LowerCorner>8.5 47.25</ows:LowerCorner><ows:UpperCorner>13.5 50.5</ows:UpperCorner></ows:WGS84BoundingBox>${TEMPLATE}`,
        }) + tileGrid({ levels: levels(0, 19) }),
      ),
    )
    expect(service).toMatchObject({
      title: 'Kacheln von Beispielland',
      fees: 'frei',
      accessConstraints: null,
      layerLimit: 1,
    })
    expect(form(service)).toMatchObject({
      name: 'Karte topo',
      role: 'overlay',
      url_template: 'https://tiles.example.org/topo/default/web/{z}/{y}/{x}.png',
      attribution: 'Amt &amp; Söhne',
      min_zoom: '0',
      max_zoom: '19',
      tile_size: 256,
      bounds_west: '8.5',
      bounds_south: '47.25',
      bounds_east: '13.5',
      bounds_north: '50.5',
    })
  })

  it('writes the start of the level names into the address', () => {
    const named = levels(0, 30, zoom => `EPSG:900913:${zoom}`)
    const contents =
      tileLayer({ name: 'amt:karte', grids: { 'EPSG:900913': null } }) +
      tileGrid({ name: 'EPSG:900913', crs: 'urn:ogc:def:crs:EPSG::900913', levels: named })
    expect(form(read(wmts(contents, tileRequests('http://maps.example.org/gwc/wmts?map=1&amp;'))))).toMatchObject({
      url_template:
        'https://maps.example.org/gwc/wmts?map=1&SERVICE=WMTS&REQUEST=GetTile&VERSION=1.0.0&LAYER=amt:karte&STYLE=default' +
        '&FORMAT=image/png&TILEMATRIXSET=EPSG:900913&TILEMATRIX=EPSG:900913:{z}&TILEROW={y}&TILECOL={x}',
      max_zoom: '24',
    })
    const inPath = tileLayer({ grids: { 'EPSG:900913': null }, content: TEMPLATE })
    expect(
      form(read(wmts(inPath + tileGrid({ name: 'EPSG:900913', crs: 'EPSG:900913', levels: named })))).url_template,
    ).toBe('https://tiles.example.org/topo/default/EPSG%3A900913/EPSG%3A900913%3A{z}/{y}/{x}.png')
  })

  it('allows for rounded numbers, not for more', () => {
    const at = (parts: Parameters<typeof tileGrid>[0]) => problem(tileLayer({ content: TEMPLATE }) + tileGrid(parts))
    const corner = (off: number) => `${-20037508.3427892 + off} 20037508.3427892`
    expect(at({ scale: 1 + 5e-6 })).toBeNull()
    expect(at({ scale: 1 + 1e-5 })).toBe('grid')
    // A tenth of a pixel of 0.6 m at level 18, but at least one metre.
    expect(at({ levels: ['18'], from: 18, corner: corner(0.9) })).toBeNull()
    expect(at({ levels: ['18'], from: 18, corner: corner(1.1) })).toBe('grid')
    expect(at({ levels: ['0'], corner: corner(15_000) })).toBeNull()
    expect(at({ levels: ['0'], corner: corner(16_000) })).toBe('grid')
  })

  it.each([
    ['leading zeros', { levels: levels(0, 12, zoom => String(zoom).padStart(2, '0')) }, 'levelNames'],
    ['names without a number', { levels: ['a', 'b'] }, 'levelNames'],
    ['numbers of other levels', { levels: ['0', '1', '2'], from: 5 }, 'levelNames'],
    ['different starts', { levels: ['a0', 'b1'] }, 'levelNames'],
    ['one name of another kind', { levels: ['0', '1', 'x', '3'] }, 'levelNames'],
    ['another projection', { crs: 'urn:ogc:def:crs:EPSG::25832' }, 'projection'],
    ['other scales', { scale: 1.02 }, 'grid'],
    ['a corner with swapped numbers', { corner: '20037508.3427892 -20037508.3427892' }, 'grid'],
    ['another corner', { corner: '-46133.17 6301219.54' }, 'grid'],
    ['another tile size', { tileSize: 1024 }, 'grid'],
    ['no levels', { levels: [] }, 'grid'],
  ])('does not offer a grid with %s', (_, parts, reason) => {
    expect(problem(tileLayer({ content: TEMPLATE }) + tileGrid(parts))).toBe(reason)
  })

  it('uses the longest part of a grid without a gap', () => {
    const grid = tileGrid({ levels: levels(0, 6) })
    const gap = grid.replace(/<TileMatrix><ows:Identifier>2<.*?<\/TileMatrix>/s, '')
    expect(gap).not.toBe(grid)
    const range = (contents: string) => {
      const { min_zoom, max_zoom } = form(read(wmts(contents)))
      return [min_zoom, max_zoom]
    }
    expect(range(tileLayer({ content: TEMPLATE }) + gap)).toEqual(['3', '6'])
    expect(range(tileLayer({ grids: { web: ['0', '1', '2', '4'] }, content: TEMPLATE }) + grid)).toEqual(['0', '2'])
  })

  it('leaves out levels that differ from the map', () => {
    const contents = (own: string) =>
      tileLayer({ content: TEMPLATE }) +
      tileGrid({ levels: levels(4, 8), from: 4 }).replace('</TileMatrixSet>', `${own}</TileMatrixSet>`)
    const [half] = tileGrid({ levels: ['half'], from: 3, scale: 0.7 }).match(/<TileMatrix>.*<\/TileMatrix>/s) ?? []
    expect(form(read(wmts(contents(half ?? ''))))).toMatchObject({ min_zoom: '4', max_zoom: '8' })
  })

  it('says when a layer has tiles at none of the levels', () => {
    for (const none of [[], ['7']]) {
      expect(problem(tileLayer({ grids: { web: none }, content: TEMPLATE }) + tileGrid())).toBe('scale')
    }
  })

  it('takes rounded numbers and grids that start later', () => {
    const rounded = tileGrid({ levels: levels(6, 16), from: 6, corner: '-2.003750834E7 2.0037508E7' })
    expect(form(read(wmts(tileLayer({ content: TEMPLATE }) + rounded)))).toMatchObject({
      min_zoom: '6',
      max_zoom: '16',
    })
  })

  it.each([
    'EPSG:3857',
    'urn:ogc:def:crs:EPSG:3857',
    'urn:ogc:def:crs:EPSG:6.18:3:3857',
    'urn:x-ogc:def:crs:EPSG:3857',
    'urn:ogc:def:crs:EPSG:6.18.3:3857',
    'urn:ogc:def:crs:EPSG::900913',
  ])('knows the projection of the map as %s', crs => {
    expect(problem(tileLayer({ content: TEMPLATE }) + tileGrid({ crs }))).toBeNull()
  })

  it('uses only levels the layer has tiles for', () => {
    const contents =
      tileLayer({ grids: { web: ['5', '6', '7'] }, content: TEMPLATE }) + tileGrid({ levels: levels(0, 19) })
    expect(form(read(wmts(contents)))).toMatchObject({ min_zoom: '5', max_zoom: '7' })
  })

  it('chooses the usable grid with the most levels, then the usual size', () => {
    const contents =
      tileLayer({ grids: { utm: null, large: null, short: null, long: null, missing: null }, content: TEMPLATE }) +
      tileGrid({ name: 'utm', crs: 'EPSG:25832', levels: levels(0, 20) }) +
      tileGrid({ name: 'large', tileSize: 512, levels: levels(0, 15) }) +
      tileGrid({ name: 'short', levels: levels(0, 5) }) +
      tileGrid({ name: 'long', levels: levels(0, 15) })
    expect(form(read(wmts(contents)))).toMatchObject({ tile_size: 256, max_zoom: '15' })
    const more = contents + tileGrid({ name: 'missing', tileSize: 512, levels: levels(0, 16) })
    expect(form(read(wmts(more)))).toMatchObject({ tile_size: 512, max_zoom: '16' })
    const onlyLarge =
      tileLayer({ grids: { large: null }, content: TEMPLATE }) + tileGrid({ name: 'large', tileSize: 512 })
    expect(form(read(wmts(onlyLarge)))).toMatchObject({ tile_size: 512, min_zoom: '0', max_zoom: '3' })
  })

  it('requests a style the service has', () => {
    const styles = `<Style><ows:Identifier>hell</ows:Identifier><ows:Title>Hell</ows:Title></Style>
      <Style isDefault="true"><ows:Identifier>dunkel grau</ows:Identifier></Style>`
    const service = read(wmts(tileLayer({ styles, content: TEMPLATE }) + tileGrid()))
    expect(service.layers[0].styles).toEqual([
      { name: 'hell', title: 'Hell' },
      { name: 'dunkel grau', title: 'dunkel grau' },
    ])
    expect(form(service).url_template).toContain('/topo/dunkel%20grau/web/')
    expect(form(service, 'hell').url_template).toContain('/topo/hell/web/')
    const first = styles.replace(' isDefault="true"', '')
    expect(form(read(wmts(tileLayer({ styles: first, content: TEMPLATE }) + tileGrid()))).url_template).toContain(
      '/hell/',
    )
    const repeated = `${first}<Style><ows:Identifier>hell</ows:Identifier></Style><Style><ows:Title>Ohne Name</ows:Title></Style>`
    expect(
      read(wmts(tileLayer({ styles: repeated, content: TEMPLATE }) + tileGrid())).layers[0].styles.map(s => s.name),
    ).toEqual(['hell', 'dunkel grau'])
  })

  it('requests a photo for a base map', () => {
    const service = (content: string, formats: string[]) =>
      read(wmts(tileLayer({ formats, content }) + tileGrid(), tileRequests('/wmts')))
    const photo = service('', ['image/jpeg'])
    expect(photo.layers[0].opaque).toBe(true)
    expect(form(photo).url_template).toContain('FORMAT=image/jpeg')
    const both = service(
      TEMPLATE + tileTemplate('https://a.example/{TileMatrix}/{TileCol}/{TileRow}.jpg?format=image/jpeg', 'image/jpeg'),
      ['image/jpeg', 'image/png'],
    )
    expect(both.layers[0].opaque).toBe(false)
    expect(form(both).url_template).toMatch(/\.png$/)
    expect(form(both, '', 'base')).toMatchObject({
      role: 'base',
      url_template: 'https://a.example/{z}/{x}/{y}.jpg?format=image/jpeg',
    })
  })

  it('does not fix the date of today in the address', () => {
    const template = tileTemplate('https://a.example/{Time}/{TileMatrix}/{TileCol}/{TileRow}')
    const time = (value: string, content = template) =>
      tileLayer({ content: `<Dimension><ows:Identifier>TIME</ows:Identifier>${value}</Dimension>${content}` }) +
      tileGrid()
    const inPath = (value: string) =>
      form(read(wmts(time(`<Default>${value}</Default>`)))).url_template.replace('/{z}/{x}/{y}', '')
    expect(inPath('current')).toBe('https://a.example/current')
    expect(inPath('100 m')).toBe('https://a.example/100%20m')
    expect(inPath('2026-05-01T00:00:00Z')).toBe('https://a.example/default')
    expect(inPath('20260501')).toBe('https://a.example/default')
    expect(inPath('2026')).toBe('https://a.example/2026')
    expect(problem(time('<Value>2020</Value>'))).toBe('parameters')
    expect(problem(tileLayer({ content: template }) + tileGrid())).toBe('parameters')

    const requested = (value: string) => read(wmts(time(value, ''), tileRequests('/wmts')))
    expect(form(requested('<Default>2026-05-01</Default>')).url_template).toMatch(/&TILECOL=\{x\}$/)
    expect(requested('<Value>2020</Value>').layers[0].problem).toBe('parameters')
    // A template without the dimension does not need its value.
    expect(problem(time('<Value>2020</Value>', TEMPLATE))).toBeNull()
  })

  it('uses another way to request tiles when one cannot be used', () => {
    const unknown = tileTemplate('https://a.example/{Secret}/{TileMatrix}/{TileCol}/{TileRow}')
    expect(form(read(wmts(tileLayer({ content: unknown + TEMPLATE }) + tileGrid()))).url_template).toMatch(
      /^https:\/\/tiles\.example\.org\//,
    )
    expect(
      form(read(wmts(tileLayer({ content: unknown }) + tileGrid(), tileRequests('/wmts')))).url_template,
    ).toContain('/wmts?SERVICE=WMTS&')
    // The JPEG template is broken, so a base map takes the other format.
    const jpeg = unknown.replace('image/png', 'image/jpeg')
    expect(form(read(wmts(tileLayer({ content: jpeg + TEMPLATE }) + tileGrid())), '', 'base').url_template).toMatch(
      /\.png$/,
    )
    expect(problem(tileLayer({ content: tileTemplate('https://a.example/{TileMatrix}/{TileCol}') }) + tileGrid())).toBe(
      'parameters',
    )
  })

  it('leaves out layers without a name', () => {
    const nameless = tileLayer().replace('<ows:Identifier>topo</ows:Identifier>', '')
    expect(read(wmts(nameless + tileLayer({ name: 'b' }) + tileGrid())).layers.map(({ name }) => name)).toEqual(['b'])
  })

  it('finds the address for parameters among several', () => {
    const soap = tileRequests('https://soap.example/wmts', 'SOAP')
    const [platform] = tileRequests('https://kvp.example/wmts', ' kvp ').match(/<ows:DCP>.*<\/ows:DCP>/s) ?? []
    const both = soap.replace('</ows:Operation>', `${platform}</ows:Operation>`)
    expect(form(read(wmts(tileLayer() + tileGrid(), both))).url_template).toMatch(/^https:\/\/kvp\.example\//)
    // Other limits of an address do not say how requests are written.
    const other = tileRequests('/wmts', 'x').replace('GetEncoding', 'Other')
    expect(problem(tileLayer() + tileGrid(), other)).toBeNull()
  })

  it('says when tiles cannot be requested', () => {
    expect(problem(tileLayer({ formats: ['image/svg+xml'] }) + tileGrid())).toBe('format')
    expect(problem(tileLayer() + tileGrid(), tileRequests('https://a.example/wmts', 'SOAP'))).toBe('parameters')
    const file = read(wmts(tileLayer() + tileGrid()), 'https://a.example/WMTSCapabilities.xml')
    expect(file.layers[0].problem).toBe('parameters')
    expect(form(read(wmts(tileLayer() + tileGrid()))).url_template).toMatch(
      /^https:\/\/maps\.example\.org\/wmts\?SERVICE=WMTS&/,
    )
  })

  it('sends a key of the entered address only to the same server', () => {
    const at = (server: string) =>
      form(
        read(
          wmts(tileLayer({ content: tileTemplate(`https://${server}/{TileMatrix}/{TileCol}/{TileRow}`) }) + tileGrid()),
          'https://maps.example.org/wmts/WMTSCapabilities.xml?key=k&service=WMTS',
        ),
      ).url_template
    expect(at('maps.example.org')).toBe('https://maps.example.org/{z}/{x}/{y}?key=k')
    expect(at('tiles.example.org')).toBe('https://tiles.example.org/{z}/{x}/{y}')
    expect(at('maps.example.org:8443')).toBe('https://maps.example.org:8443/{z}/{x}/{y}')
  })
})
