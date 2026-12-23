import { expect, it } from 'vitest'
import { duplicateNameDetails, duplicateNames } from './equipmentNames'

const labels = {
  purchased: (date: string) => `bought ${date}`,
  created: (date: string) => `added ${date}`,
  ordinal: (index: number) => `No. ${index}`,
}

it('finds names that more than one piece of equipment shares, ignoring case and spaces', () => {
  expect(
    duplicateNames([
      { id: 'a', name: 'Commuter 26' },
      { id: 'b', name: ' commuter 26' },
      { id: 'c', name: 'Gravel' },
    ]),
  ).toEqual(new Set(['a', 'b']))
})

it('tells equipment with one name apart by model, then by date, then by creation order', () => {
  const byModel = duplicateNameDetails(
    [
      { id: 'a', name: 'Commuter', brand: 'Town', model: 'One' },
      { id: 'b', name: 'Commuter', brand: 'Town', model: 'Two' },
      { id: 'c', name: 'Solo', brand: 'Town', model: 'One' },
    ],
    labels,
  )
  expect(byModel).toEqual(
    new Map([
      ['a', 'Town One'],
      ['b', 'Town Two'],
    ]),
  )

  const byDate = duplicateNameDetails(
    [
      { id: 'a', name: 'Commuter', model: 'Same', purchased_at: '2025-01-18', created_at: '2026-12-01T07:40:00Z' },
      { id: 'b', name: 'Commuter', model: 'Same', created_at: '2026-12-01T07:40:01Z' },
    ],
    labels,
  )
  expect(byDate.get('a')).toBe('bought 2025-01-18')
  expect(byDate.get('b')).toBe('added 2026-12-01T07:40:01Z')

  const byOrder = duplicateNameDetails(
    [
      { id: 'b', name: 'Commuter', created_at: '2026-12-02T00:00:00Z' },
      { id: 'a', name: 'Commuter', created_at: '2026-12-01T00:00:00Z' },
      { id: 'c', name: 'Commuter' },
    ],
    labels,
  )
  // Without a model and with a missing date, the creation order is the only detail left.
  expect(byOrder).toEqual(
    new Map([
      ['b', 'No. 3'],
      ['a', 'No. 2'],
      ['c', 'No. 1'],
    ]),
  )
})
