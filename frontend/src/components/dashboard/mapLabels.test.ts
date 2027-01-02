import { describe, expect, it } from 'vitest'
import type { AreaMap } from '@/api/areaMap'
import { mapLabels } from './mapLabels'

const size = { width: 1000, height: 500 }
const area = {
  bbox: [11, 47, 11.2, 47.1] as [number, number, number, number],
  left: -10,
  top: -10,
  width: 1020,
  height: 520,
}
const place = (name: string, x: number, y: number) => ({ name, kind: 'village' as const, x, y })
const names = (
  places: AreaMap['places'],
  { track = [] as [number, number][][], most = 9, summits = false, ground = 480 } = {},
) => {
  const map = { width: 1020, height: 520, places, summits: [{ name: 'Testkopf', elevation_m: 2000, x: 510, y: 110 }] }
  return mapLabels(map as AreaMap, area, size, track, () => ground, { most, summits }).map(({ name }) => name)
}

describe('mapLabels', () => {
  it('leaves out what would lie on something else', () => {
    expect(
      names(
        [
          place('Frei', 210, 210),
          place('Nachbar', 230, 220),
          place('Rand', 14, 300),
          place('Quelle', 950, 25),
          place('Profil', 510, 490),
          place('Weg', 710, 310),
        ],
        {
          // No point of the track is near the name, only the line between two.
          track: [
            [
              [400, 300],
              [1000, 300],
            ],
          ],
        },
      ),
    ).toEqual(['Frei'])
  })

  it('shows summits only with the terrain and no more names than wanted', () => {
    const places = [place('Eins', 210, 210), place('Zwei', 410, 310)]
    expect(names(places)).toEqual(['Eins', 'Zwei'])
    expect(names(places, { summits: true })).toEqual(['Eins', 'Zwei', 'Testkopf'])
    expect(names(places, { summits: true, most: 1 })).toEqual(['Eins'])
  })
})
