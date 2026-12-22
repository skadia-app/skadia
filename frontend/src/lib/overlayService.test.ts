import { afterEach, describe, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { wms130 } from '@/test/wmsService'
import { loadOverlayService } from './overlayService'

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
    expect(await load()).toEqual({ times: [] })
    vi.stubGlobal('fetch', async () => new Response('', { status: 500 }))
    await expect(load()).rejects.toThrow('refused')
  })
})
