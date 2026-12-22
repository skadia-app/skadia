import { afterEach, describe, expect, it, vi } from 'vitest'
import { getToken } from '@/lib/auth'
import { loadVectorOverlay, readVectorOverlay, VectorOverlayError } from './vectorOverlay'

vi.mock('@/lib/auth', () => ({ getToken: vi.fn() }))

const STYLE_URL = 'https://maps.example.org/styles/trails/style.json'
const PREFIX = 'user-user-overlay-1:'
const line = { id: 'paths', type: 'line', source: 'trails', 'source-layer': 'path' }
const style = (extra: object = {}) => ({
  version: 8,
  sources: { trails: { type: 'vector', url: 'https://tiles.example.org/trails.json' } },
  layers: [line],
  ...extra,
})
const read = (value: unknown) => readVectorOverlay(value, STYLE_URL, PREFIX)

function problemOf(value: unknown) {
  try {
    read(value)
  } catch (error) {
    return error instanceof VectorOverlayError ? error.problem : error
  }
}

afterEach(() => vi.unstubAllGlobals())

describe('readVectorOverlay', () => {
  it('takes over areas, lines, circles and images with ids of their own', () => {
    const { sources, layers, missing, otherLayers } = read(
      style({
        layers: [
          { ...line, id: 'areas', type: 'fill', paint: { 'fill-color': '#fff' } },
          line,
          { ...line, id: 'points', type: 'circle' },
        ],
      }),
    )
    expect(Object.keys(sources)).toEqual([`${PREFIX}trails`])
    expect(layers.map(({ id, type, source }) => [id, type, source])).toEqual([
      [`${PREFIX}areas`, 'fill', `${PREFIX}trails`],
      [`${PREFIX}paths`, 'line', `${PREFIX}trails`],
      [`${PREFIX}points`, 'circle', `${PREFIX}trails`],
    ])
    expect(layers[0].paint).toEqual({ 'fill-color': '#fff' })
    expect({ missing, otherLayers }).toEqual({ missing: [], otherLayers: 0 })
  })

  it('names what an overlay cannot show and leaves out hidden layers without a word', () => {
    const { layers, missing, otherLayers, sources } = read(
      style({
        sources: { ...style().sources, dem: { type: 'raster-dem', url: 'https://tiles.example.org/dem.json' } },
        layers: [
          { id: 'paper', type: 'background' },
          { id: 'shade', type: 'hillshade', source: 'dem' },
          { ...line, id: 'names', type: 'symbol' },
          { ...line, id: 'swamp', type: 'fill', paint: { 'fill-pattern': 'swamp' } },
          { ...line, id: 'hidden', type: 'symbol', layout: { visibility: 'none' } },
          { ...line, id: 'density', type: 'heatmap' },
          { ...line, id: 'fading', paint: { 'line-opacity': ['*', ['zoom'], 0.1] } },
          { ...line, id: 'state', paint: { 'line-color': ['global-state', 'color'] } },
          { ...line, id: 'lost', source: 'nowhere' },
          line,
          line,
          'nonsense',
        ],
      }),
    )
    expect(layers.map(({ id }) => id)).toEqual([`${PREFIX}paths`])
    expect(Object.keys(sources)).toEqual([`${PREFIX}trails`])
    expect(new Set(missing)).toEqual(new Set(['relief', 'background', 'labels', 'patterns']))
    // Density, fading, state, lost, the second one with the same id and the text.
    expect(otherLayers).toBe(6)
  })

  it('names the relief when the style has a terrain or sky', () => {
    expect(read(style({ terrain: { source: 'dem' } })).missing).toEqual(['relief'])
    expect(read(style({ sky: {} })).missing).toEqual(['relief'])
  })

  it('reads relative addresses from the address of the style and keeps the placeholders', () => {
    const { sources } = read(
      style({
        sources: {
          trails: { type: 'vector', tiles: ['../../tiles/{z}/{x}/{y}.pbf'], maxzoom: 14, attribution: 'Example' },
          spots: { type: 'geojson', data: 'spots.geojson' },
          photo: { type: 'raster', url: '/photo.json' },
        },
        layers: [line, { ...line, id: 'spots', source: 'spots' }, { id: 'photo', type: 'raster', source: 'photo' }],
      }),
    )
    expect(sources).toEqual({
      [`${PREFIX}trails`]: {
        type: 'vector',
        tiles: ['https://maps.example.org/tiles/{z}/{x}/{y}.pbf'],
        maxzoom: 14,
        attribution: 'Example',
      },
      [`${PREFIX}spots`]: { type: 'geojson', data: 'https://maps.example.org/styles/trails/spots.geojson' },
      [`${PREFIX}photo`]: { type: 'raster', url: 'https://maps.example.org/photo.json' },
    })
  })

  it.each([
    ['http', { type: 'vector', url: 'http://tiles.example.org/trails.json' }],
    ['one http address of several', { type: 'vector', tiles: ['https://a.example/{z}', 'http://b.example/{z}'] }],
    ['a script', { type: 'geojson', data: 'javascript:alert(1)' }],
    ['a scheme of a map program', { type: 'vector', url: 'program://trails' }],
    ['no address', { type: 'vector' }],
    ['another kind of source', { type: 'video', urls: ['https://a.example/film.mp4'] }],
  ])('does not load a source with %s', (_, trails) => {
    expect(problemOf(style({ sources: { trails } }))).toBe('nothing_left')
  })

  it('allows addresses of this Skadia', () => {
    const url = `${window.location.origin}/tiles/trails.json`
    expect(Object.values(read(style({ sources: { trails: { type: 'vector', url } } })).sources)).toEqual([
      { type: 'vector', url },
    ])
  })

  it('refuses what is no style, shows nothing or has too many layers', () => {
    expect(problemOf({ layers: [] })).toBe('no_style')
    expect(problemOf(style({ version: 7 }))).toBe('no_style')
    expect(problemOf(null)).toBe('no_style')
    expect(problemOf(style({ layers: [{ id: 'paper', type: 'background' }] }))).toBe('nothing_left')
    const lines = (count: number) => Array.from({ length: count }, (_, i) => ({ ...line, id: `line-${i}` }))
    expect(problemOf(style({ layers: lines(301) }))).toBe('too_many_layers')
    expect(read(style({ layers: lines(300) })).layers).toHaveLength(300)
  })
})

describe('loadVectorOverlay', () => {
  const load = (url = STYLE_URL) =>
    loadVectorOverlay({ scope: 'user', key: 'user-overlay-1' }, url, new AbortController().signal)

  it('sends the login only to the tile service of this Skadia', async () => {
    vi.mocked(getToken).mockReturnValue('synthetic-token')
    const fetchMock = vi.fn(async (_url: string, _init: RequestInit) => new Response(JSON.stringify(style())))
    vi.stubGlobal('fetch', fetchMock)
    expect((await load()).layers.map(({ id }) => id)).toEqual([`${PREFIX}paths`])
    await load('/styles/trails.json')
    await load('/api/v1/tiles/style/trails')
    await load('https://styles.example.org/api/v1/tiles/style/trails')
    expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([
      STYLE_URL,
      `${window.location.origin}/styles/trails.json`,
      `${window.location.origin}/api/v1/tiles/style/trails`,
      'https://styles.example.org/api/v1/tiles/style/trails',
    ])
    expect(fetchMock.mock.calls[0][1]).toMatchObject({ credentials: 'omit' })
    expect(fetchMock.mock.calls.map(([, init]) => init.headers)).toEqual([
      undefined,
      undefined,
      { Authorization: 'Bearer synthetic-token' },
      undefined,
    ])
  })

  it.each([
    ['refused', () => new Response('', { status: 403 })],
    ['no_style', () => new Response('<html>')],
    ['too_large', () => new Response('x', { headers: { 'content-length': '5242881' } })],
    [
      'unreachable',
      () => {
        throw new TypeError('Failed to fetch')
      },
    ],
  ])('reports %s', async (problem, answer) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => answer()),
    )
    await expect(load()).rejects.toMatchObject({ problem })
  })
})
