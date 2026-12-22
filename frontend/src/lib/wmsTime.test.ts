import { afterEach, describe, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { wms130 } from '@/test/wmsService'
import { loadTimes, MAX_STEPS, neighbours, parseTimes, timeFormatter } from './wmsTime'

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

describe('loadTimes', () => {
  afterEach(() => vi.unstubAllGlobals())

  const layer = {
    url_template:
      'https://{switch:a,b}.example.org/wms?key=k&SERVICE=WMS&VERSION=1.3.0&LAYERS=relief,rain%2Csnow&TIME={time}&BBOX={bbox-epsg-3857}',
  } as MapLayer
  const answer = (layers: string) =>
    vi.fn(async (_address: string) => new Response(wms130({ layers: `<Layer>${layers}</Layer>` })))

  it('asks the service of the map for the times of its layers', async () => {
    const named = (name: string, times: string) => `<Layer><Name>${name}</Name>${times}</Layer>`
    const fetchMock = answer(
      named('snow', '<Dimension name="time">2029</Dimension>') +
        named('relief', '') +
        named('rain,snow', '<Dimension name="time">2030</Dimension>'),
    )
    vi.stubGlobal('fetch', fetchMock)
    expect(await loadTimes(layer, new AbortController().signal)).toMatchObject([{ value: '2030' }])
    expect(fetchMock.mock.calls.map(([address]) => address)).toEqual([
      'https://a.example.org/wms?key=k&SERVICE=WMS&VERSION=1.3.0&REQUEST=GetCapabilities',
    ])
  })

  it('also finds the times when the comma between the names is escaped', async () => {
    vi.stubGlobal('fetch', answer('<Name>snow</Name><Dimension name="time">2030</Dimension>'))
    expect(await loadTimes(layer, new AbortController().signal)).toMatchObject([{ value: '2030' }])
  })

  it('has none for a map without them and fails without an answer', async () => {
    vi.stubGlobal('fetch', answer('<Name>relief</Name>'))
    expect(await loadTimes(layer, new AbortController().signal)).toEqual([])
    vi.stubGlobal('fetch', async () => new Response('', { status: 500 }))
    await expect(loadTimes(layer, new AbortController().signal)).rejects.toThrow('refused')
  })
})
