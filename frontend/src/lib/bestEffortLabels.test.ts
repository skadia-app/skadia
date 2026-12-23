import { describe, expect, it } from 'vitest'
import { formatBestEffortDifference, formatBestEffortDisplay, formatBestEffortValue } from './bestEffortLabels'
import type { UnitFormatOptions } from './units'

const imperial: UnitFormatOptions = { locale: 'en-US', units: 'imperial' }
const frenchMetric: UnitFormatOptions = { locale: 'fr-FR', units: 'metric' }
const metric: UnitFormatOptions = { locale: 'en-US', units: 'metric' }

describe('best effort difference formatting', () => {
  it.each([
    ['sup_longest_distance', 800, metric, '800 m'],
    ['sup_longest_distance', 0.3, metric, '< 1 m'],
    ['sup_longest_distance', 0.1, imperial, '< 1 ft'],
    ['sup_most_elevation', 0.4, metric, '< 1 m'],
    ['sup_most_elevation', 0.4, imperial, '1 ft'],
    ['sup_biggest_climb', 0.1, imperial, '< 1 ft'],
    ['sup_longest_duration', 0.4, metric, '< 1s'],
    ['power_20min', 0.4, imperial, '< 1 W'],
    ['power_20min', 0.5, metric, '1 W'],
  ])('formats a difference in %s of %d', (category, difference, options, expected) => {
    expect(formatBestEffortDifference(category, difference, options)).toBe(expected)
  })
})

describe('best effort value formatting', () => {
  it('formats superlative distances and elevations with the active unit system', () => {
    expect(formatBestEffortValue('sup_longest_distance', null, 16_093.44, imperial)).toBe('10.0 mi')
    expect(formatBestEffortValue('sup_most_elevation', null, 1_000, imperial)).toBe('3,281 ft')
  })

  it('formats cycling distance records as active-unit speed', () => {
    expect(formatBestEffortDisplay('dist_10km', 1_800, null, 'cycling', imperial)).toEqual({
      primary: '12.4 mph',
      secondary: '30:00',
    })
  })

  it('formats power records with locale-aware grouping', () => {
    const expectedWatts = new Intl.NumberFormat('fr-FR', { maximumFractionDigits: 0 }).format(1235)
    expect(formatBestEffortValue('power_5min', null, 1234.6, frenchMetric)).toBe(`${expectedWatts} W`)
  })
})
