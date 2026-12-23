import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { estimatedWindow, forecastInsufficient, forecastRangeText, formatDueWindow } from './forecastWindow'
import type { TaskForecast } from '@/api/workshop'

const window = { from: '2027-05-02T22:00:00Z', through: '2027-05-09T22:00:00Z' }

function forecast(fields: Partial<TaskForecast>): TaskForecast {
  return {
    taskId: 't',
    asOf: '2027-03-10T12:00:00Z',
    from: '2026-12-10T00:00:00Z',
    throughExclusive: '2027-03-10T00:00:00Z',
    active: true,
    eligibleDays: 40,
    uses: 12,
    missingDays: 0,
    missingUses: 0,
    estimated: false,
    ...fields,
  }
}

describe('forecast windows', () => {
  it('uses the window of an estimate and the single day of older servers', () => {
    expect(estimatedWindow({ estimated: true, dueAt: window.from, dueWindow: window })).toBe(window)
    expect(estimatedWindow({ estimated: true, dueAt: window.from })).toEqual({
      from: window.from,
      through: window.from,
    })
    expect(estimatedWindow({ estimated: false, dueAt: window.from, dueWindow: window })).toBeUndefined()
  })

  it('formats the local days of the workshop zone as a range', () => {
    expect(formatDueWindow(window, 'Europe/Berlin', 'de')).toBe('03.–10.05.2027')
    expect(formatDueWindow({ from: window.from, through: window.from }, 'Europe/Berlin', 'de')).toBe('03.05.2027')
    expect(formatDueWindow({ from: 'x', through: window.from }, 'UTC', 'de')).toBeUndefined()
  })

  it('says that the estimate holds only if usage stays the same', async () => {
    await i18n.changeLanguage('de')
    expect(
      forecastRangeText({ estimated: true, dueAt: window.from, dueWindow: window }, 'Europe/Berlin', 'de', i18n.t),
    ).toBe('ca. 03.–10.05.2027, bei gleichbleibender Nutzung')
    expect(forecastRangeText({ dueAt: window.from }, 'Europe/Berlin', 'de', i18n.t)).toBeUndefined()
  })

  it('treats missing days or uses without an estimate as too little data', () => {
    expect(forecastInsufficient(forecast({ missingUses: 2 }))).toBe(true)
    expect(forecastInsufficient(forecast({ missingDays: 3, estimated: true }))).toBe(false)
    expect(forecastInsufficient(forecast({}))).toBe(false)
  })
})
