import { describe, expect, it, vi } from 'vitest'
import * as maplibregl from 'maplibre-gl'
import { ensureActivityTrackLayer, setActivityTrackData } from '../activityTrackLayer'
import { buildHighRateSportFeatures } from '../useMetricColoring'

type WorkerMessage = { data: { data: GeoJSON.FeatureCollection; geojsonVtOptions: { tolerance: number } } }

const LIBRARY_TOLERANCE = 6 // 0.375 px at 8192 tile units per 512 px

const track = (count: number): [number, number][] => Array.from({ length: count }, (_, i) => [i * 0.00001, 0])
const line = (coordinates: [number, number][]): GeoJSON.Feature => ({
  type: 'Feature',
  properties: { inside: true },
  geometry: { type: 'LineString', coordinates },
})
const colored = (count: number) =>
  track(count).map(([lng, lat]) =>
    line([
      [lng, lat],
      [lng + 0.00001, lat],
    ]),
  )

// The tolerance is changed on the library's own source, so these tests use the
// real class and look at what it sends to its worker.
function realSource(initial: GeoJSON.Feature[] = []) {
  const sent: { lines: number; tolerance: number }[] = []
  const actor = {
    sendAsync: vi.fn(async ({ data }: WorkerMessage) => {
      sent.push({ lines: data.data.features.length, tolerance: data.geojsonVtOptions.tolerance })
      return {}
    }),
  }
  let source: maplibregl.GeoJSONSource | undefined
  const map = {
    getSource: () => source,
    getLayer: () => undefined,
    addLayer: vi.fn(),
    addSource: (id: string, options: maplibregl.GeoJSONSourceSpecification) => {
      const Source = maplibregl.GeoJSONSource as unknown as new (...args: unknown[]) => maplibregl.GeoJSONSource
      source = new Source(id, options, { getActor: async () => actor })
    },
  }
  ensureActivityTrackLayer(map as unknown as maplibregl.Map, '#f00', { type: 'FeatureCollection', features: initial })
  return { source: source!, sent }
}

describe('activity track tiling', () => {
  it('keeps every short colored section but simplifies long lines, whichever was drawn before', async () => {
    const { source, sent } = realSource()
    await setActivityTrackData(source, colored(300))
    await setActivityTrackData(source, [line(track(10_000))])
    await setActivityTrackData(source, colored(300))
    expect(sent).toEqual([
      { lines: 300, tolerance: 0 },
      { lines: 1, tolerance: LIBRARY_TOLERANCE },
      { lines: 300, tolerance: 0 },
    ])
  })

  it('gives the latest data its own tolerance when it replaces data still being sent', async () => {
    const { source, sent } = realSource()
    void setActivityTrackData(source, [line(track(10_000))])
    void setActivityTrackData(source, [line(track(9_000))])
    await setActivityTrackData(source, colored(300))
    expect(sent.at(-1)).toEqual({ lines: 300, tolerance: 0 })
  })

  // Cut into pieces, a long track disappears at world zoom: every piece alone is below the tolerance there.
  it('hands a long GPS track over in one simplified line', async () => {
    const { source, sent } = realSource()
    await setActivityTrackData(source, buildHighRateSportFeatures(track(50_000), 1000, undefined))
    expect(sent).toEqual([{ lines: 1, tolerance: LIBRARY_TOLERANCE }])
  })

  it('never draws a long line unsimplified because of short ones next to it', async () => {
    const { source, sent } = realSource()
    await setActivityTrackData(source, [line(track(10_000)), ...colored(1000)])
    expect(sent[0].tolerance).toBe(LIBRARY_TOLERANCE)
  })

  it('counts a line as long from 32 points on', async () => {
    const { source, sent } = realSource()
    await setActivityTrackData(source, [line(track(31))])
    await setActivityTrackData(source, [line(track(32))])
    expect(sent.map(({ tolerance }) => tolerance)).toEqual([0, LIBRARY_TOLERANCE])
  })

  it('applies the same rule to the data a new source starts with', async () => {
    const short = realSource(colored(300))
    const long = realSource([line(track(10_000))])
    await short.source.load()
    await long.source.load()
    expect(short.sent[0].tolerance).toBe(0)
    expect(long.sent[0].tolerance).toBe(LIBRARY_TOLERANCE)
  })
})
