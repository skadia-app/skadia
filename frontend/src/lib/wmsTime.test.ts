import { describe, expect, it, vi } from 'vitest'
import { endFormatter, MAX_STEPS, neighbours, parseTimes, type TimeStep, timeFormatter, timesAround } from './wmsTime'

const NOW = Date.UTC(2031, 4, 1, 12, 2, 30)
const values = (listed: string) => parseTimes(listed, NOW).map(({ value }) => value)

describe('parseTimes', () => {
  it('reads a list as it is written, the newest first', () => {
    expect(
      values('2031-05-01T10:00Z, 2031-05-01T10:05:00.000Z,2031-05-01T13:00:00+02:00,2030,2031-02,2031-05-01'),
    ).toEqual([
      '2031-05-01T13:00:00+02:00',
      '2031-05-01T10:05:00.000Z',
      '2031-05-01T10:00Z',
      '2031-05-01',
      '2031-02',
      '2030',
    ])
  })

  it.each([
    [
      'minutes',
      '2031-05-01T10:00:00Z/2031-05-01T10:12:00Z/PT5M',
      ['2031-05-01T10:10:00Z', '2031-05-01T10:05:00Z', '2031-05-01T10:00:00Z'],
    ],
    [
      'fractions of the start',
      '2031-05-01T10:00:00.000Z/2031-05-01T11:00:00Z/PT1H',
      ['2031-05-01T11:00:00.000Z', '2031-05-01T10:00:00.000Z'],
    ],
    [
      'a start without seconds',
      '2031-05-01T10:00Z/2031-05-01T10:01Z/PT30S',
      ['2031-05-01T10:01Z', '2031-05-01T10:00:30Z', '2031-05-01T10:00Z'],
    ],
    [
      'hours from a date on',
      '2031-05-01/2031-05-01T02:00Z/PT1H',
      ['2031-05-01T02:00:00Z', '2031-05-01T01:00:00Z', '2031-05-01'],
    ],
    ['days', '2031-02-27/2031-03-01/P1D', ['2031-03-01', '2031-02-28', '2031-02-27']],
    ['weeks', '2031-05-01/2031-05-20/P1W', ['2031-05-15', '2031-05-08', '2031-05-01']],
    [
      'months of different length',
      '2032-01-31/2032-04-30/P1M',
      ['2032-04-30', '2032-03-31', '2032-02-29', '2032-01-31'],
    ],
    ['years', '2028/2031/P1Y', ['2031', '2030', '2029', '2028']],
    [
      'until now',
      '2031-05-01T11:00:00Z/current/PT30M',
      ['2031-05-01T12:00:00Z', '2031-05-01T11:30:00Z', '2031-05-01T11:00:00Z'],
    ],
    ['a single one', '2031-05-01/2031-05-01/P1D', ['2031-05-01']],
    ['continuous', '2031-05-01/2031-05-03/PT0S', ['2031-05-03', '2031-05-01']],
    ['without a period', '2031-05-01/2031-05-03', ['2031-05-03', '2031-05-01']],
    ['without a period until now', '2031-05-01/present', ['2031-05-01']],
    ['a start without a zone', '2031-05-01T10:00/2031-05-01T10:05/PT5M', ['2031-05-01T10:05', '2031-05-01T10:00']],
  ])('calculates an interval: %s', (_, listed, expected) => {
    expect(values(listed)).toEqual(expected)
  })

  it('leaves out the word for the current state and what is no time', () => {
    expect(
      values(
        'current,,yesterday,2031-02-30,2031-05-03/2031-05-01/P1D,2031-05-01/soon/P1D,2031-05-01T24:00Z,2031-05-01T10:60Z,2031-05-01',
      ),
    ).toEqual(['2031-05-01'])
  })

  it('takes the newest of many without calculating the others', () => {
    const steps = parseTimes('1900-01-01T00:00:00Z/2031-05-01T00:00:00Z/PT1S', NOW)
    expect(steps).toHaveLength(MAX_STEPS)
    expect(steps[0].value).toBe('2031-05-01T00:00:00Z')
    expect(steps[999].value).toBe('2031-04-30T23:43:21Z')
    const mixed = parseTimes('2031-05-02/2031-05-04/P1D,1900-01-01/2031-05-02/P1D,2031-05-03', NOW)
    expect(mixed.slice(0, 4).map(({ value }) => value)).toEqual([
      '2031-05-04',
      '2031-05-03',
      '2031-05-02',
      '2031-05-01',
    ])
    expect(mixed).toHaveLength(MAX_STEPS)
  })
})

describe('long lists', () => {
  it('counts a repeated time once and tells dates of different precision apart', () => {
    const repeated = [...Array(MAX_STEPS).fill('2031-05-02'), '2031-01-01', '2031-01', '2031'].join()
    expect(values(repeated)).toEqual(['2031-05-02', '2031-01-01', '2031-01', '2031'])
  })

  it('reads many overlapping intervals without calculating all of their times', () => {
    const minute = (i: number) => String(i % 60).padStart(2, '0')
    const listed = Array.from(
      { length: 1000 },
      (_, i) => `2031-01-01T00:${minute(Math.floor(i / 60))}:${minute(i)}Z/2031-05-01T00:00:00Z/PT1M`,
    ).join()
    const written = vi.spyOn(Date.prototype, 'toISOString')
    const steps = parseTimes(listed, NOW)
    expect(steps).toHaveLength(MAX_STEPS)
    expect(steps[0].value).toBe('2031-05-01T00:00:00Z')
    // One for each time and a few for those that newer ones replace, not a million.
    expect(written.mock.calls.length).toBeLessThan(20 * MAX_STEPS)
    written.mockRestore()
  })

  it('stops when thousands of intervals have the same times', () => {
    const day = (i: number) => new Date(Date.UTC(1990, 0, 1 + i)).toISOString().slice(0, 10)
    const listed = Array.from({ length: 12_000 }, (_, i) => `${day(i)}T00:00Z/2031-05-01T00:00:00Z/PT1M`).join()
    const looked = vi.spyOn(Date.prototype, 'getTime')
    const steps = parseTimes(listed, NOW)
    expect(steps).toHaveLength(MAX_STEPS)
    expect(steps[0].at).toBe(Date.UTC(2031, 4, 1))
    // Not 1,000 for each interval.
    expect(looked.mock.calls.length).toBeLessThan(2_000_000)
    looked.mockRestore()
  })

  it('has no times for an interval that begins with the present', () => {
    expect(values('present/2031-06-01T00:00Z/P1D')).toEqual([])
  })

  it('reads the end of a list that is too long', () => {
    expect(values(`${'2030-01-01,'.repeat(100_000)}2031-05-01`)).toEqual(['2031-05-01', '2030-01-01'])
  })
})

describe('neighbours', () => {
  const steps = parseTimes('2031-05-01T11:00Z/2031-05-01T13:00Z/PT1H', NOW)
  it('starts at the present time while the current state is shown', () => {
    expect(neighbours(steps, null, NOW)).toEqual({ earlier: steps[1], later: steps[0] })
  })
  it('steps to the next time and ends with the list', () => {
    expect(neighbours(steps, steps[1], NOW)).toEqual({ earlier: steps[2], later: steps[0] })
    expect(neighbours(steps, steps[0], NOW).later).toBeUndefined()
    expect(neighbours(steps, steps[2], NOW).earlier).toBeUndefined()
  })
})

it('shows a time of day in the zone of the browser and a date as it is', () => {
  const [time, day, month, year] = parseTimes('2031-05-01T10:00:00Z,2031-05-01,2031-04,2030', NOW)
  const format = timeFormatter('de')
  const local = new Date(time.at)
  expect(format(time)).toContain(
    `${String(local.getHours()).padStart(2, '0')}:${String(local.getMinutes()).padStart(2, '0')}`,
  )
  expect([day, month, year].map(format)).toEqual(['01.05.2031', 'April 2031', '2030'])
  // Two times of the same minute must not look the same.
  expect(format({ ...time, at: time.at + 30_000 })).toBe(`${format(time)}:30`)
})

describe('timesAround', () => {
  const step = (at: number): TimeStep => ({ value: `${at}`, at, precision: 'time' })
  /** From 0 to 99, the newest first. */
  const steps = Array.from({ length: 100 }, (_, i) => step(99 - i))
  const ends = (at: number, of = steps) => {
    const around = timesAround(of, at)
    return [around.length, around[0]?.at, around.at(-1)?.at]
  }

  it.each([
    ['as many before as after', 50, [24, 39, 62]],
    ['more after the first ones', 3, [24, 0, 23]],
    ['the first ones after a time before all', -5, [24, 0, 23]],
    ['more before the last ones', 95, [24, 76, 99]],
    ['the last ones before a time after all', 500, [24, 76, 99]],
  ])('has %s', (_, at, expected) => {
    expect(ends(at)).toEqual(expected)
  })

  it('has all when there are few', () => {
    expect(ends(50, steps.slice(0, 5))).toEqual([5, 95, 99])
    expect(ends(50, [])).toEqual([0, undefined, undefined])
  })
})

describe('endFormatter', () => {
  const ends = (first: Date, last: Date, precision: TimeStep['precision'] = 'time') => {
    const steps = [first, last].map((date): TimeStep => ({ value: '', at: date.getTime(), precision }))
    return steps.map(endFormatter('de', steps[0], steps[1]))
  }

  it('leaves out what both ends share', () => {
    expect(ends(new Date(2031, 4, 1, 10), new Date(2031, 4, 1, 12, 30))).toEqual(['10:00', '12:30'])
    expect(ends(new Date(2031, 4, 1, 23), new Date(2031, 4, 2, 1))).toEqual(['01.05., 23:00', '02.05., 01:00'])
    expect(ends(new Date(2030, 11, 31, 23), new Date(2031, 0, 1, 1))).toEqual([
      '31.12.2030, 23:00',
      '01.01.2031, 01:00',
    ])
    expect(ends(new Date(Date.UTC(2030, 0, 1)), new Date(Date.UTC(2031, 0, 1)), 'year')).toEqual(['2030', '2031'])
  })
})
