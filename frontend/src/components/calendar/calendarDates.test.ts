import { describe, expect, it } from 'vitest'
import type { Activity } from '@/api/types'
import { activitiesByDay, dateKey, formatCalendarDayHeading } from './calendarDates'

const activity = (id: string, started_at: string, timezone?: string): Activity =>
  ({ id, started_at, timezone }) as Activity

describe('calendar dates', () => {
  it('groups activities in their recorded timezone and retains input order', () => {
    const first = activity('first', '2027-01-02T00:30:00Z', 'America/Los_Angeles')
    const second = activity('second', '2027-01-01T22:00:00Z', 'UTC')
    const next = activity('next', '2027-01-01T22:00:00Z', 'Pacific/Kiritimati')
    expect([...activitiesByDay([first, second, next])]).toEqual([
      ['2027-01-01', [first, second]],
      ['2027-01-02', [next]],
    ])
  })

  it('keeps the original date prefix for missing or invalid timezone information', () => {
    const missing = activity('missing', '2027-01-02T00:30:00Z')
    const invalid = activity('invalid', '2027-01-02T00:30:00Z', 'Not/AZone')
    expect(activitiesByDay([missing, invalid]).get('2027-01-02')).toEqual([missing, invalid])
    expect(activitiesByDay([]).size).toBe(0)
  })

  it('formats calendar dates and headings without shifting local days', () => {
    const day = new Date(2027, 0, 2, 12)
    expect(dateKey(day)).toBe('2027-01-02')
    expect(formatCalendarDayHeading(day, 'en-US')).toBe('Saturday, January 2')
    expect(formatCalendarDayHeading(day, 'de-DE')).toBe('Samstag, 2. Januar')
  })
})
