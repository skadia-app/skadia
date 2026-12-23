import { describe, expect, it } from 'vitest'
import { activityPlaceText } from '@/lib/activityFacts'

describe('activityPlaceText', () => {
  it('joins start, end and region and names a round trip once', () => {
    const region = { start_state: 'Region', start_country: 'Land' }
    expect(activityPlaceText({ start_city: 'Nordstadt', end_city: 'Südstadt', ...region })).toBe(
      'Nordstadt → Südstadt · Region, Land',
    )
    expect(activityPlaceText({ start_city: 'Nordstadt', end_city: 'Nordstadt' })).toBe('Nordstadt')
    expect(activityPlaceText(region)).toBeNull()
  })
})
