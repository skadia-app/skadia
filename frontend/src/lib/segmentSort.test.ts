import { describe, expect, it } from 'vitest'
import { FASTEST_FIRST, SEGMENT_SORTS, sortName, sortNamed, sortOwnTimes, toggleSort } from './segmentSort'

const time = (id: string, elapsed_time_s: number, day: string, start: string) => ({
  id,
  elapsed_time_s,
  day,
  started_at: `${day}T06:00:00Z`,
  traversal_started_at: start,
})
const ids = (times: { id: string }[]) => times.map(({ id }) => id).join('')

describe('order of own times', () => {
  const laps = [
    time('c', 50, '2026-05-10', '2026-05-10T10:20:00Z'),
    time('a', 52, '2026-05-10', '2026-05-10T10:00:00Z'),
    time('e', 48, '2026-05-10', '2026-05-10T10:40:00Z'),
    time('b', 50, '2026-05-10', '2026-05-10T10:10:00Z'),
    time('d', 50, '2026-05-10', '2026-05-10T10:30:00Z'),
  ]

  it('orders laps of one day by their start, descending exactly the other way round', () => {
    expect(ids(sortOwnTimes(laps, { by: 'date', order: 'asc' }))).toBe('abcde')
    expect(ids(sortOwnTimes(laps, { by: 'date', order: 'desc' }))).toBe('edcba')
  })

  it('puts the earlier of equal times first', () => {
    expect(ids(sortOwnTimes(laps, FASTEST_FIRST))).toBe('ebcda')
    expect(ids(sortOwnTimes(laps, { by: 'time', order: 'desc' }))).toBe('adcbe')
  })

  it('falls back to the id and to the day the browser works out', () => {
    const same = { elapsed_time_s: 50, started_at: '2026-05-31T22:30:00Z' }
    const late = { ...same, id: 'z', timezone: 'Asia/Tokyo' }
    const early = { ...same, id: 'b', timezone: 'UTC' }
    expect(ids(sortOwnTimes([late, { ...early, id: 'a' }, early], { by: 'date', order: 'asc' }))).toBe('abz')
  })
})

it('reverses the active column and starts another with the fastest or the latest', () => {
  expect(toggleSort(FASTEST_FIRST, 'time')).toEqual({ by: 'time', order: 'desc' })
  expect(toggleSort(FASTEST_FIRST, 'date')).toEqual({ by: 'date', order: 'desc' })
  expect(toggleSort({ by: 'date', order: 'desc' }, 'time')).toEqual(FASTEST_FIRST)
})

it('names every order for the address and ignores other names', () => {
  expect(SEGMENT_SORTS.map(name => sortName(sortNamed(name)!))).toEqual([...SEGMENT_SORTS])
  expect(sortNamed('name-asc')).toBeUndefined()
  expect(sortNamed(null)).toBeUndefined()
})
