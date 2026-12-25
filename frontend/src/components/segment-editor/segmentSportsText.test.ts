import { describe, expect, it } from 'vitest'
import { segmentPredicatesForSelection } from '@/lib/segmentProjection'
import { expandCategoryToSportTypes } from '@/lib/sportCategoryHelpers'
import { segmentSportsText } from './segmentSportsText'

const texts = { all: 'alle', none: 'keine' }
const text = (keys: string[] | null, grouped?: boolean) =>
  segmentSportsText(segmentPredicatesForSelection('standard', keys), 'standard', 'de', texts, grouped)

describe('segmentSportsText', () => {
  it('names complete categories instead of their sports', () => {
    const bike = expandCategoryToSportTypes('bike')
    expect(text(null)).toBe('alle')
    expect(text([])).toBe('keine')
    expect(text([...bike, 'running'])).toBe('Rad, Laufen')
    expect(text([...bike, `${bike[0]}:road`])).toBe('Rad')
  })

  it('names every sport on request', () => {
    const bike = expandCategoryToSportTypes('bike')
    expect(text(bike, false).split(', ').length).toBe(bike.length)
    expect(text(bike, false)).not.toBe('Rad')
  })
})
