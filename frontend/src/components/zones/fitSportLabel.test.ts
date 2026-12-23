import { describe, expect, it } from 'vitest'
import { fitSportLabel } from './fitSportLabel'

describe('fitSportLabel', () => {
  it.each([
    ['cycling', 'generic', 0, 'Cycling'],
    ['cycling', 'mountain', 8, 'Cycling (Mountainbike)'],
    ['cycling', 'generic', 99, 'Cycling (99)'],
    ['e_biking', 'generic', 0, 'Cycling · Electric assist'],
  ])('names %s/%s (%i)', (sport_type, sub_type, sub_sport, label) => {
    expect(fitSportLabel({ sport_type, sub_type, sub_sport }, 'en')).toBe(label)
  })
})
