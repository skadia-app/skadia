import { describe, expect, it } from 'vitest'
import { compareChangeInstants, resolveChangeTime, resolveLocalInstant, type ChangeTimeValue } from './changeTimeValue'
import { formatChangeInstant, atLocalMidnight } from './dates'

const zone = 'Europe/Berlin'
const now = new Date('2026-12-01T00:00:00Z')

describe('workshop effective timestamps', () => {
  it('distinguishes the two occurrences of a repeated local time and rejects a gap', () => {
    const repeated = { mode: 'date', date: '2026-10-25', time: '02:30' } as const
    expect(resolveChangeTime(repeated, { zone }, now)).toEqual({
      ok: false,
      error: 'fold',
      candidates: [
        { at: '2026-10-25T00:30:00.000Z', offsetSeconds: 7200 },
        { at: '2026-10-25T01:30:00.000Z', offsetSeconds: 3600 },
      ],
    })
    expect(resolveChangeTime({ ...repeated, offsetSeconds: 3600 }, { zone }, now)).toEqual({
      ok: true,
      at: '2026-10-25T01:30:00.000Z',
    })
    expect(resolveChangeTime({ ...repeated, date: '2026-03-29' }, { zone }, now)).toEqual({ ok: false, error: 'gap' })
  })

  it('uses the workshop day boundary for date-only values and keeps explicit seconds', () => {
    expect(resolveChangeTime({ mode: 'dateOnly', date: '2026-03-29' }, { zone }, now)).toEqual({
      ok: true,
      at: '2026-03-28T23:00:00.000Z',
    })
    expect(resolveChangeTime({ mode: 'date', date: '2026-03-29', time: '04:03:02' }, { zone }, now)).toEqual({
      ok: true,
      at: '2026-03-29T02:03:02.000Z',
    })
    expect(resolveChangeTime({ mode: 'date', date: '2026-03-29', time: '04:03' }, { zone }, now)).toEqual({
      ok: true,
      at: '2026-03-29T02:03:00.000Z',
    })
    expect(resolveChangeTime({ mode: 'dateOnly', date: '2026-02-29' }, { zone }, now)).toEqual({
      ok: false,
      error: 'invalid',
    })
    expect(resolveChangeTime({ mode: 'dateOnly', date: '2026-12-02' }, { zone }, now)).toEqual({
      ok: false,
      error: 'future',
    })
  })

  it('starts a plain date at the first instant of that local day where the clock skips or repeats midnight', () => {
    for (const [zone, date, at] of [
      ['America/Sao_Paulo', '2018-11-04', '2018-11-04T03:00:00.000Z'],
      ['America/Havana', '2025-11-02', '2025-11-02T04:00:00.000Z'],
    ]) {
      expect(resolveChangeTime({ mode: 'dateOnly', date }, { zone }, now)).toEqual({ ok: true, at })
      expect(resolveLocalInstant(date, '', zone)).toEqual({ ok: true, at })
    }
    expect(resolveLocalInstant('', '08:00', zone)).toEqual({ ok: false, error: 'invalid' })
  })

  it('pins activity boundaries and compares same-instant order without dropping submillisecond precision', () => {
    const at = '2026-03-30T00:30:00.123456789Z'
    const activities = [{ id: 'ride', title: 'Morning ride', startedAt: at }]
    const operations = [{ id: 'switch', at: '2026-03-30T02:30:00.123456789+02:00', order: 2, kind: 'move' }]
    expect(
      resolveChangeTime(
        { mode: 'before', activityId: 'ride', beforeId: 'switch' },
        { zone, activities, operations },
        now,
      ),
    ).toEqual({
      ok: true,
      at,
      beforeId: 'switch',
      anchor: { activityId: 'ride', boundary: 'start' },
    })
    expect(resolveChangeTime({ mode: 'after', activityId: 'ride' }, { zone, activities }, now)).toEqual({
      ok: false,
      error: 'missingEnd',
    })
    expect(resolveChangeTime({ mode: 'original' }, { zone, original: { at } }, now)).toMatchObject({ ok: true, at })
    expect(compareChangeInstants(at, '2026-03-30T00:30:00.123456790Z')).toBeLessThan(0)
  })

  it('ties an entry to its activity while its instant stays, and lets go of one that has been moved', () => {
    const at = '2025-03-19T10:00:00Z'
    const anchor = { activityId: 'ride-1', boundary: 'end' } as const
    const typed = { mode: 'date', date: '2025-03-19', time: '11:00' } as const
    const resolve = (value: ChangeTimeValue, drifted?: boolean) =>
      resolveChangeTime(value, { zone, original: { at, anchor, drifted } }, new Date('2025-04-01T00:00:00Z'))
    expect(resolve({ mode: 'original' })).toMatchObject({ ok: true, anchor })
    expect(resolve(typed)).toMatchObject({ ok: true, anchor })
    expect(resolve({ ...typed, time: '11:01' })).toEqual({ ok: true, at: '2025-03-19T10:01:00.000Z' })
    for (const value of [typed, { mode: 'original' } as const])
      expect(resolve(value, true)).not.toHaveProperty('anchor', anchor)
  })
})

describe('formatChangeInstant', () => {
  it('shows date and minutes in the workshop zone without offset or fractions', () => {
    const text = formatChangeInstant('2026-12-19T02:14:39.943123Z', 'de', zone)
    expect(text).toBe('19. Dez. 2026, 03:14')
  })

  it('keeps seconds that were entered and names the zone only on request', () => {
    expect(formatChangeInstant('2026-03-29T02:03:02Z', 'de', zone)).toBe('29. März 2026, 04:03:02')
    expect(formatChangeInstant('2026-03-29T02:03:00.000Z', 'de', zone)).toBe('29. März 2026, 04:03')
    expect(formatChangeInstant('2026-10-25T00:30:00.000Z', 'de', zone, { zoneName: true })).toMatch(/02:30.*MESZ/)
    expect(formatChangeInstant('2026-10-25T01:30:00.000Z', 'de', zone, { zoneName: true })).toMatch(/02:30.*MEZ/)
  })

  it('shows only the date of an entry recorded at midnight of the workshop zone when asked to', () => {
    const midnight = '2026-02-21T23:00:00Z'
    expect(atLocalMidnight(midnight, zone)).toBe(true)
    expect(formatChangeInstant(midnight, 'de', zone, { dayAtMidnight: true })).toBe('22. Feb. 2026')
    expect(formatChangeInstant(midnight, 'de', zone)).toBe('22. Feb. 2026, 00:00')
    // Midnight in another zone or a moment after midnight keeps its time.
    expect(atLocalMidnight('2026-02-22T00:00:00Z', zone)).toBe(false)
    expect(atLocalMidnight('2026-02-21T23:00:00.001Z', zone)).toBe(false)
    expect(formatChangeInstant('2026-02-22T00:00:00Z', 'de', zone, { dayAtMidnight: true })).toBe(
      '22. Feb. 2026, 01:00',
    )
  })
})
