import { afterEach, describe, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { wms130 } from '@/test/wmsService'
import { hasOverlayService, loadOverlayService } from './overlayService'

const mapOf = (parameters: string) =>
  ({
    source_kind: 'raster_tiles',
    url_template: `https://{switch:a,b}.example.org/wms?key=k&SERVICE=WMS&VERSION=1.3.0&REQUEST=GetMap&BBOX={bbox-epsg-3857}&${parameters}`,
  }) as MapLayer
const layer = mapOf('LAYERS=relief,rain%2Csnow&TIME={time}')

const answer = (layers: string) =>
  vi.fn(async (_address: string) => new Response(wms130({ layers: `<Layer>${layers}</Layer>` })))
const named = (name: string, content: string) =>
  `<Layer><Name>${name}</Name><Title>Title of ${name}</Title>${content}</Layer>`
const load = (map = layer) => loadOverlayService(map, new AbortController().signal)

afterEach(() => vi.unstubAllGlobals())

describe('the times of an overlay', () => {
  it('are those of its layers, as the service of the map names them', async () => {
    const fetchMock = answer(
      named('snow', '<Dimension name="time">2029</Dimension>') +
        named('relief', '') +
        named('rain,snow', '<Dimension name="time">2030</Dimension>'),
    )
    vi.stubGlobal('fetch', fetchMock)
    expect((await load()).times).toMatchObject([{ value: '2030' }])
    expect(fetchMock.mock.calls.map(([address]) => address)).toEqual([
      'https://a.example.org/wms?key=k&SERVICE=WMS&VERSION=1.3.0&REQUEST=GetCapabilities',
    ])
  })

  it('are also found when the comma between the names is escaped', async () => {
    vi.stubGlobal('fetch', answer(named('snow', '<Dimension name="time">2030</Dimension>')))
    expect((await load()).times).toMatchObject([{ value: '2030' }])
  })

  it('are none for a map without them, and fail without an answer', async () => {
    vi.stubGlobal('fetch', answer(named('relief', '')))
    expect(await load()).toEqual({ times: [], legends: [] })
    vi.stubGlobal('fetch', async () => new Response('', { status: 500 }))
    await expect(load()).rejects.toThrow('refused')
  })
})

describe('the legends of an overlay', () => {
  const style = (name: string, address: string, format = 'image/png') =>
    `<Style><Name>${name}</Name><LegendURL><Format>${format}</Format>
      <OnlineResource xmlns:xlink="http://www.w3.org/1999/xlink" xlink:href="${address}"/></LegendURL></Style>`
  const bare = '<Style><Name>bare</Name></Style>'

  it('are those of the styles it is drawn in, the top layer first', async () => {
    vi.stubGlobal(
      'fetch',
      answer(
        named('a', style('one', '/legend/a1.png') + style('two', '/legend/a2.png')) +
          named('b', style('one', '/legend/b1.png') + style('two', '/legend/b2.png')) +
          named('c', bare + style('two', '/legend/c2.png')) +
          named('d', style('one', '/legend/d1.png')),
      ),
    )
    // The service draws c in a style without a legend, and d is not on the map.
    const { legends } = await load(mapOf('LAYERS=a,b,c&STYLES=two,,'))
    expect(legends).toEqual([
      { title: 'Title of b', address: 'https://a.example.org/legend/b1.png?key=k' },
      { title: 'Title of a', address: 'https://a.example.org/legend/a2.png?key=k' },
    ])
  })

  it('are left out for a shipped map whose service has none that explains anything', async () => {
    vi.stubGlobal('fetch', async () => answer(named('a', style('one', '/legend/a.png')))(''))
    const map = { ...mapOf('LAYERS=a'), key: 'dwd_satellite' }
    expect((await load(map)).legends).toHaveLength(1)
    expect((await load({ ...map, is_system: true })).legends).toEqual([])
  })

  it('are shown once for layers that share one', async () => {
    const same = style('one', '/legend/roads.png')
    vi.stubGlobal('fetch', answer(named('a', same) + named('b', style('one', '/b.png')) + named('c', same)))
    const { legends } = await load(mapOf('LAYERS=a,b,c'))
    expect(legends).toEqual([
      { title: 'Title of c, Title of a', address: 'https://a.example.org/legend/roads.png?key=k' },
      { title: 'Title of b', address: 'https://a.example.org/b.png?key=k' },
    ])
  })

  it.each(['a%2Cb,two', 'one%2Ctwo'])('are found with escaped commas in the styles %s', async styles => {
    vi.stubGlobal(
      'fetch',
      answer(
        named('a', style('a,b', '/1.png') + style('one', '/1.png')) +
          named('b', style('first', '/0.png') + style('two', '/2.png')),
      ),
    )
    const { legends } = await load(mapOf(`LAYERS=a,b&STYLES=${styles}`))
    expect(legends.map(({ address }) => new URL(address).pathname)).toEqual(['/2.png', '/1.png'])
  })

  it('are taken over from the group, over https and without a key for other servers', async () => {
    vi.stubGlobal(
      'fetch',
      answer(
        style('one', 'http://other.example.org/legend?REQUEST=GetLegendGraphic&amp;LAYER=a') +
          named('a', '') +
          named('b', style('own', '/b.tif', 'image/tiff')),
      ),
    )
    const { legends } = await load(mapOf('LAYERS=a,b&STYLES='))
    expect(legends).toEqual([
      { title: 'Title of a', address: 'https://other.example.org/legend?REQUEST=GetLegendGraphic&LAYER=a' },
    ])
  })

  it('leave out addresses that are none of the web', async () => {
    vi.stubGlobal('fetch', answer(named('a', style('one', 'javascript:alert(1)'))))
    expect((await load(mapOf('LAYERS=a'))).legends).toEqual([])
  })
})

describe('hasOverlayService', () => {
  it.each([
    ['a map service', {}, true],
    ['one that Skadia loads', { proxy_through_backend: true }, false],
    ['a vector style', { source_kind: 'vector_style' }, false],
    ['a tile server', { url_template: 'https://t.example.org/{z}/{x}/{y}.png' }, false],
    ['no address', { url_template: null }, false],
  ])('%s', (_, extra, expected) => {
    expect(hasOverlayService({ ...layer, ...extra } as MapLayer)).toBe(expected)
  })
})
