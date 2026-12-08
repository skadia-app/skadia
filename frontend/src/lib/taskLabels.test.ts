import { describe, expect, it } from 'vitest'
import { ApiError } from '@/api/client'
import { resources } from '@/i18n/resources'
import {
  describeTiming,
  formatRunTime,
  getCancelErrorToast,
  getDisabledReason,
  getRunStatusLabel,
  getSkipReasonText,
  getTaskApiErrorText,
  runDisplayStatus,
} from './taskLabels'

// Every code the admin API of the background job engine can answer with:
// the service layer's codes and the handler's own.
const API_ERROR_CODES = [
  'invalid_timing',
  'invalid_params',
  'invalid_request',
  'invalid_settings',
  'unknown_task',
  'not_found',
  'disabled',
  'task_disabled',
  'retired',
  'builtin',
  'user_scope',
  'timing_locked',
  'required',
  'not_running',
  'not_cancellable',
  'rate_limited',
  'run_now_refused',
  'run_at_in_past',
  'engine_unavailable',
  'body_too_large',
]

function apiError(status: number, code: string): ApiError {
  return new ApiError(status, JSON.stringify({ error: code, message: 'english server text' }), {
    error: code,
    message: 'english server text',
  })
}

describe('admin API error texts', () => {
  it.each(Object.keys(resources))('has a text for every error code in %s', lang => {
    const catalog = resources[lang as keyof typeof resources] as { tasks: { errors: Record<string, string> } }
    const errors = catalog.tasks.errors
    for (const code of [...API_ERROR_CODES, 'unexpected']) {
      expect(errors[code], `${lang}: ${code}`).toBeTruthy()
    }
  })

  it('localizes a known code and never shows the server message', () => {
    expect(getTaskApiErrorText(apiError(409, 'task_disabled'))).toBe(
      'Diese Aufgabe ist durch die Serverkonfiguration ausgeschaltet.',
    )
    expect(getTaskApiErrorText(apiError(400, 'something_new'))).toBe('Unerwarteter Fehler. Bitte versuche es erneut.')
    expect(getTaskApiErrorText(new Error('Failed to fetch'))).toBe('Unerwarteter Fehler. Bitte versuche es erneut.')
  })
})

describe('cancel error toast', () => {
  it('keeps errors until dismissed and lets an ended run pass as information', () => {
    expect(getCancelErrorToast(apiError(409, 'not_running'))).toEqual({
      type: 'info',
      title: 'Der Lauf ist bereits beendet.',
    })
    expect(getCancelErrorToast(apiError(409, 'not_cancellable'))).toMatchObject({
      type: 'error',
      title: 'Dieser Lauf kann nicht abgebrochen werden.',
      duration: 0,
    })
    expect(getCancelErrorToast(apiError(503, 'engine_unavailable'))).toMatchObject({
      type: 'error',
      title: 'Abbruch fehlgeschlagen',
      duration: 0,
    })
  })
})

describe('run status', () => {
  it('labels skipped runs', () => {
    expect(getRunStatusLabel('skipped')).toBe('Übersprungen')
    expect(runDisplayStatus({ status: 'completed', skipped: true })).toBe('skipped')
    expect(runDisplayStatus({ status: 'completed' })).toBe('completed')
    expect(runDisplayStatus({ status: 'failed', skipped: true })).toBe('failed')
  })

  it('localizes known skip reasons and shows unknown ones as written', () => {
    expect(getSkipReasonText('lock_busy')).toBe('Eine andere Instanz räumt gerade auf.')
    expect(getSkipReasonText('quota_reached')).toBe('quota_reached')
    expect(getSkipReasonText(null)).toBeNull()
  })
})

describe('describeTiming', () => {
  it('names the schedule zone and falls back to the default zone', () => {
    expect(
      describeTiming({ kind: 'calendar', frequency: 'daily', every: 1, time: '03:00', timezone: 'Europe/Berlin' }),
    ).toBe('täglich 03:00 Europe/Berlin')
    expect(describeTiming({ kind: 'calendar', frequency: 'daily', every: 1, time: '03:00' }, 'Europe/Berlin')).toBe(
      'täglich 03:00 Europe/Berlin',
    )
    const once = describeTiming({ kind: 'once', run_at: '2026-12-24T02:00:00Z' }, 'Europe/Berlin')
    expect(once).toContain('03:00')
    expect(once).toContain('Europe/Berlin')
  })
})

describe('formatRunTime', () => {
  const now = new Date('2026-12-08T12:00:00Z')

  it('adds the year only for another year', () => {
    expect(formatRunTime('2026-03-01T12:00:00Z', { now })).not.toContain('2026')
    expect(formatRunTime('2025-03-01T12:00:00Z', { now })).toContain('2025')
  })

  it('names the zone on request', () => {
    const plain = formatRunTime('2026-03-01T12:00:00Z', { now })
    const zoned = formatRunTime('2026-03-01T12:00:00Z', { now, withZone: true })
    expect(zoned.length).toBeGreaterThan(plain.length)
    expect(zoned.startsWith(plain)).toBe(true)
  })
})

describe('getDisabledReason', () => {
  it('names the setting for a per-setting code and keeps the raw reason as detail', () => {
    expect(getDisabledReason({ disabled_reason_code: 'job_retention_off', disabled_reason: 'RETENTION=0' })).toEqual({
      text: 'Durch die Serverkonfiguration ausgeschaltet (beide Aufbewahrungsfristen sind 0).',
      detail: 'RETENTION=0',
    })
  })

  it('has its own text for every code the server sends', () => {
    // DisabledCode values of the task catalogue (tasks_wiring.go, geodata/definitions.go).
    for (const code of ['osm_index_maintenance_off', 'job_retention_off', 'geodata_not_adopted']) {
      expect(getDisabledReason({ disabled_reason_code: code }).text).not.toBe(
        'Durch die Serverkonfiguration ausgeschaltet.',
      )
    }
  })

  it('uses the generic text for server_config and unknown codes', () => {
    expect(getDisabledReason({ disabled_reason_code: 'server_config', disabled_reason: '' }).text).toBe(
      'Durch die Serverkonfiguration ausgeschaltet.',
    )
    expect(getDisabledReason({ disabled_reason_code: 'nope' }).text).toBe(
      'Durch die Serverkonfiguration ausgeschaltet.',
    )
  })
})
