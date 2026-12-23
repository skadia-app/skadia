// A made-up index of aerial images and maps for tests.

type Corner = [longitude: number, latitude: number]

/** Closed outline of a rectangle. */
export const rectangle = (west: number, south: number, east: number, north: number): Corner[] => [
  [west, south],
  [east, south],
  [east, north],
  [west, north],
  [west, south],
]

/** An entry of the index; without outlines it covers the whole world. */
export const imagery = (id: string, properties: object = {}, ...outlines: Corner[][]) => ({
  type: 'Feature',
  properties: {
    id,
    name: `Karte ${id}`,
    type: 'tms',
    category: 'photo',
    url: `https://tiles.example.org/${id}/{zoom}/{x}/{y}.jpg`,
    ...properties,
  },
  geometry:
    outlines.length === 0
      ? null
      : outlines.length === 1
        ? { type: 'Polygon', coordinates: [outlines[0]] }
        : { type: 'MultiPolygon', coordinates: outlines.map(outline => [outline]) },
})

export const imageryIndex = (...features: unknown[]): string => JSON.stringify({ type: 'FeatureCollection', features })
