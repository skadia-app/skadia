import { beforeEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { activityCountLabel, activityKind, activityLabel } from './activityLabel'

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

const t = i18n.t.bind(i18n)

describe('activity labels', () => {
  it('names rides, runs and tours for their scopes and plain activities for everything else', () => {
    expect(
      ['bike', 'shoes', 'winter', 'water', 'diving', 'climb', 'apparel', 'other', undefined].map(activityKind),
    ).toEqual(['bike', 'shoes', 'winter', 'other', 'other', 'other', 'other', 'other', 'other'])
    expect(activityLabel(t, 'bike')).toBe('Rides')
    expect(activityLabel(t, 'shoes')).toBe('Runs')
    expect(activityLabel(t, 'winter')).toBe('Tours')
    expect(activityLabel(t, 'water')).toBe('Activities')
  })

  it('counts with the right plural and stays silent without a count', () => {
    expect(activityCountLabel(t, { activity_count: { value: 1 } } as never, 'bike')).toBe('1 ride')
    expect(activityCountLabel(t, { activity_count: { value: 34 } } as never, 'winter')).toBe('34 tours')
    expect(
      activityCountLabel(t, { activity_count: { value: 3, minimum: 3, certainty: 'minimum' } } as never, 'bike'),
    ).toBe('≥ 3 rides')
    expect(activityCountLabel(t, {}, 'bike')).toBeUndefined()
    expect(activityCountLabel(t, undefined, 'bike')).toBeUndefined()
  })
})
