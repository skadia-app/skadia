import { expect, it } from 'vitest'
import { COVERAGE_GROUPS, coverageDrawingOrder, coverageLayerId } from './coverageLayers'

it('draws land use and urbanization below the other layers of their group', () => {
  expect(COVERAGE_GROUPS.map(group => [group.entryKey, coverageDrawingOrder(group).map(coverageLayerId)])).toEqual([
    [
      'coverage-nature',
      [
        'coverage-landuse-layer',
        'coverage-forest-layer',
        'coverage-water-layer',
        'coverage-river_proximity-layer',
        'coverage-protected-layer',
      ],
    ],
    ['coverage-noise', ['coverage-noise-layer']],
    ['coverage-traffic', ['coverage-urbanization-layer', 'coverage-traffic-layer']],
  ])
})
