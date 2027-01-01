import type { GeoNotice, RouteClosure, RouteClosures } from '@/api/geoNotices'

/** An invented closure of a trail in January 2030. */
export const makeNotice = (more: Partial<GeoNotice> = {}): GeoNotice => ({
  id: 1,
  kind: 'closure',
  reason: 'logging',
  activities: ['access', 'dogs'],
  names: { de: 'Erfundener Steig' },
  descriptions: { de: '<b>Bitte</b> meiden' },
  url: 'https://example.test/notice',
  from: '2030-01-01T00:00:00Z',
  until: '2030-02-01T00:00:00Z',
  end_provisional: false,
  first_day: '2030-01-01',
  last_day: '2030-01-31',
  one_way: false,
  organization: { name: 'Erfundenes Amt' },
  publisher: { name: 'Erfundener Park', url: 'https://example.test/park' },
  credit: {
    author: { name: 'Erfundener Park' },
    license: { name: 'Lizenz 1', uri: 'https://example.test/license' },
    required: true,
    datasets: [{ title: 'Erfundene Daten', url: 'https://example.test/data' }],
  },
  source: { name: 'Quelle', url: 'https://example.test' },
  last_success: '2030-01-05T10:00:00Z',
  stale: false,
  ...more,
})

export const makeRouteClosure = (more: Partial<RouteClosure> = {}): RouteClosure => ({
  ...makeNotice(),
  stretches: [
    {
      line: 0,
      from_m: 100,
      to_m: 200,
      path: [
        [11, 47.001],
        [11, 47.002],
      ],
    },
  ],
  ...more,
})

/** The answer of the server for a route, by default without a closure. */
export const makeRouteClosures = (closures: RouteClosure[] = [], more: Partial<RouteClosures> = {}): RouteClosures => ({
  server_time: '2030-01-10T12:00:00Z',
  tile_state: 'a',
  last_success: '2030-01-10T10:00:00Z',
  stale: false,
  closures,
  ...more,
})
