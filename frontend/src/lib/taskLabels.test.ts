import { describe, expect, it } from 'vitest'
import { ApiError } from '@/api/client'
import { resources } from '@/i18n/resources'
import { i18n } from '@/i18n/i18n'
import {
  describeTiming,
  formatDueTime,
  formatRunTime,
  getCancelErrorToast,
  getDisabledReason,
  getFailure,
  getRecomputeStartErrorText,
  getRunMessage,
  getRunNote,
  getScheduleFailure,
  getScheduleOffReason,
  getTaskDescription,
  getTaskLabel,
  getTriggeredByLabel,
  getRunStatusLabel,
  getSkipReasonText,
  getTaskApiErrorText,
  runDisplayStatus,
  scheduleDisplayStatus,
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
  'run_now_not_offered',
  'run_at_in_past',
  'engine_unavailable',
  'body_too_large',
  'schedule_kind_not_offered',
  'feature_unavailable',
  'invalid_selection',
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

describe('recompute start error texts', () => {
  it('names a missing feature, an invalid selection and any code with a text', () => {
    expect(getRecomputeStartErrorText(new ApiError(503, '', { code: 'feature_unavailable' }))).toBe(
      'Diese Funktion ist auf diesem Server gerade nicht verfügbar. Wähle einen anderen Umfang.',
    )
    expect(getRecomputeStartErrorText(new ApiError(400, '', { detail: 'invalid filter' }))).toBe(
      'Die Auswahl ist ungültig oder zu groß. Wähle weniger Aktivitäten oder einen anderen Filter.',
    )
    expect(getRecomputeStartErrorText(apiError(503, 'engine_unavailable'))).toBe(
      'Auf diesem Server laufen gerade keine Hintergrund-Jobs. Bitte versuche es später erneut.',
    )
  })

  it('has no specific text for errors without a reason of their own', () => {
    expect(getRecomputeStartErrorText(new ApiError(500, ''))).toBeNull()
    expect(getRecomputeStartErrorText(apiError(409, 'something_new'))).toBeNull()
    expect(getRecomputeStartErrorText(new Error('Failed to fetch'))).toBeNull()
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

  it('shows a run stopped on request as cancelled, not as failed', () => {
    expect(getRunStatusLabel('cancelled')).toBe('Abgebrochen')
    expect(runDisplayStatus({ status: 'failed', error: 'cancelled', message_code: 'cancelled' })).toBe('cancelled')
    expect(runDisplayStatus({ status: 'failed', error: 'cancelled' })).toBe('cancelled')
    expect(runDisplayStatus({ status: 'failed', error: 'boom', message_code: 'timeout' })).toBe('failed')
    expect(runDisplayStatus({ status: 'completed', error: 'cancelled' })).toBe('completed')
    expect(scheduleDisplayStatus({ last_status: 'failed', last_error: 'cancelled' })).toBe('cancelled')
    expect(scheduleDisplayStatus({ last_status: 'failed', last_error: null, last_message_code: 'cancelled' })).toBe(
      'cancelled',
    )
    expect(scheduleDisplayStatus({ last_status: 'failed', last_error: 'x' })).toBe('failed')
    expect(scheduleDisplayStatus({ last_status: null, last_error: null })).toBeNull()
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

  it('names map data updates and falls back for other events', () => {
    expect(describeTiming({ kind: 'event', event_key: 'geodata.changed' })).toBe('nach Kartenupdates')
    expect(describeTiming({ kind: 'event', event_key: 'other.event' })).toBe('bei Ereignis')
    expect(describeTiming({ kind: 'event' })).toBe('bei Ereignis')
  })

  it('describes a manual schedule without a time', () => {
    expect(describeTiming({ kind: 'manual' })).toBe('nur durch Regeln oder von Hand')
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

describe('getTriggeredByLabel', () => {
  it('names the map data update for runs started by that event', () => {
    expect(getTriggeredByLabel('event', 'geodata.changed')).toBe('Kartenupdate')
  })

  it('keeps the generic label for other or unknown events', () => {
    expect(getTriggeredByLabel('event', 'other.event')).toBe('Ereignis')
    expect(getTriggeredByLabel('event')).toBe('Ereignis')
    expect(getTriggeredByLabel('event', null)).toBe('Ereignis')
  })

  it('ignores the event for runs that other things started', () => {
    expect(getTriggeredByLabel('schedule', 'geodata.changed')).toBe('Zeitplan')
    expect(getTriggeredByLabel(null)).toBe('Zeitplan')
    expect(getTriggeredByLabel('something')).toBe('Unbekannt')
  })
})

describe('getScheduleOffReason', () => {
  it('names the engine switching a schedule off because its owner may no longer run it', () => {
    expect(getScheduleOffReason({ enabled: false, last_error: 'owner_not_permitted' })).toBe(
      'Abgeschaltet, weil der Besitzer diese Aufgabe nicht mehr ausführen darf',
    )
  })

  it('has nothing for a schedule that is on or was switched off otherwise', () => {
    expect(getScheduleOffReason({ enabled: true, last_error: 'owner_not_permitted' })).toBeNull()
    expect(getScheduleOffReason({ enabled: false, last_error: null })).toBeNull()
    expect(getScheduleOffReason({ enabled: false, last_error: 'timeout' })).toBeNull()
  })
})

describe('formatDueTime', () => {
  const now = new Date(2026, 11, 9, 10, 0)

  it('gives the time alone for today', () => {
    const due = formatDueTime(new Date(2026, 11, 9, 14, 30).toISOString(), now)
    expect(due).toEqual({ time: '14:30', sameDay: true })
  })

  it('adds the day for another day', () => {
    const due = formatDueTime(new Date(2026, 11, 10, 14, 30).toISOString(), now)
    expect(due?.sameDay).toBe(false)
    expect(due?.time).toContain('14:30')
    expect(due?.time).toContain('10.12.')
  })

  it('has nothing for a missing or invalid instant', () => {
    expect(formatDueTime(null, now)).toBeNull()
    expect(formatDueTime('not a date', now)).toBeNull()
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

describe('getRunMessage (cleanup messages)', () => {
  const msg = (code: string, params: Record<string, unknown>) => getRunMessage({ message_code: code, params })

  it('uses plural forms and keeps the operating system error out of the text', () => {
    expect(
      msg('geodata.cleanup.files_kept', { cells: 'routing_tile/47_11', count: 1, detail: 'permission denied' }),
    ).toEqual({
      text: 'Eine Zelle konnte nicht gelöscht werden; der nächste Lauf versucht es erneut: routing_tile/47_11',
      detail: 'permission denied',
    })
    expect(msg('geodata.cleanup.files_kept', { cells: 'a, b', count: 2, detail: 'x' })?.text).toBe(
      '2 Zellen konnten nicht gelöscht werden; der nächste Lauf versucht es erneut: a, b',
    )
    expect(msg('geodata.cleanup.skipped_desired', { cells: 'a, b, c', count: 3 })).toEqual({
      text: '3 Zellen wurden nicht gelöscht, weil ein Gebiet sie inzwischen braucht: a, b, c',
      detail: null,
    })
  })

  it('names an intermediate kind by its label, not by its code', () => {
    const kept = msg('geodata.cleanup.intermediate_kept', {
      kind: 'source',
      kind_key: 'geodata.cleanup.intermediate.source.label',
      count: 2,
      detail: 'device busy',
    })
    expect(kept).toEqual({
      text: 'Kartendateien ohne Gebiet: 2 Dateien konnten nicht gelöscht werden; der nächste Lauf versucht es erneut.',
      detail: 'device busy',
    })
    expect(
      msg('geodata.cleanup.intermediate_kept', {
        kind: 'dem_source',
        kind_key: 'geodata.cleanup.intermediate.dem_source.label',
        count: 0,
        detail: 'directory not configured',
      })?.text,
    ).toBe(
      'Quelldateien der Höhendaten: Das Verzeichnis fehlt oder ist nicht eingerichtet, deshalb wurde nichts gelöscht. Die Löschanfrage bleibt bestehen; der nächste Lauf versucht es erneut.',
    )
  })

  it('reports files that appeared after the confirmation with their size', () => {
    const base = { kind: 'filtered', kind_key: 'geodata.cleanup.intermediate.filtered.label', gone: 0 }
    expect(msg('geodata.cleanup.intermediate_changed', { ...base, count: 1, bytes: 2048 })?.text).toBe(
      'Gefilterte Kartendateien: Löschen erledigt, soweit bestätigt. Eine Datei (2 KB) kam nach deiner Bestätigung hinzu und bleibt erhalten; lösche sie bei Bedarf erneut.',
    )
    expect(msg('geodata.cleanup.intermediate_changed', { ...base, count: 0, bytes: 0, gone: 2 })?.text).toBe(
      'Gefilterte Kartendateien: Löschen erledigt. Bestätigte Dateien, die inzwischen wieder gebraucht werden oder schon fehlten, blieben unberührt.',
    )
  })

  it('has every plural form of the cleanup messages in every locale', () => {
    const forms: Record<string, string[]> = {
      skipped_desired: ['one', 'other'],
      files_kept: ['one', 'other'],
      intermediate_kept: ['zero', 'one', 'other'],
      intermediate_changed: ['zero', 'one', 'other'],
    }
    for (const [lang, catalog] of Object.entries(resources)) {
      const cleanup = (catalog as { geodata: { cleanup: Record<string, unknown> } }).geodata.cleanup
      for (const [code, suffixes] of Object.entries(forms)) {
        for (const suffix of suffixes) {
          expect(cleanup[`${code}_${suffix}`], `${lang}: ${code}_${suffix}`).toBeTruthy()
          expect(String(cleanup[`${code}_${suffix}`]), `${lang}: ${code}_${suffix}`).not.toContain('{{error}}')
        }
      }
    }
  })

  it('returns nothing for a run without a message or with an unknown code', () => {
    expect(getRunMessage({ message_code: null, params: null })).toBeNull()
    expect(getRunMessage({ message_code: 'geodata.cleanup.something_new', params: {} })).toBeNull()
  })
})

describe('getFailure', () => {
  const rawError = 'geodata: 1 of 2 areas failed\nrouting_landmarks_failed: landmark preprocessing: out of memory'
  const landmarksText =
    'Das Berechnen der Landmarken ist fehlgeschlagen. Der nächste Lauf versucht es erneut; schlägt es weiter fehl, prüfe das Server-Log.'

  it('takes the text from the failure code and keeps the stored error as detail', () => {
    expect(
      getFailure({ message_code: 'geodata.errors.landmarks_failed', params: { failures: 1 }, error: rawError }),
    ).toEqual({ text: landmarksText, detail: rawError })
    expect(
      getFailure({ message_code: 'geodata.errors.landmarks_failed', params: { failures: 3 }, error: rawError })?.text,
    ).toBe(
      'Das Berechnen der Landmarken ist 3-mal hintereinander fehlgeschlagen. Weitere Versuche folgen in größeren Abständen; prüfe das Server-Log.',
    )
    expect(
      getFailure({ message_code: 'geodata.errors.landmarks_failed', params: { failures: 0 }, error: rawError })?.text,
    ).toBe(landmarksText)
  })

  it('counts the failed areas and adds a failed landmark computation', () => {
    expect(
      getFailure({ message_code: 'geodata.errors.areas_failed', params: { failed: 1, total: 2 }, error: rawError })
        ?.text,
    ).toBe('1 von 2 Gebieten ist fehlgeschlagen; den Grund zeigt das Gebiet unter Daten.')
    expect(
      getFailure({
        message_code: 'geodata.errors.areas_failed',
        params: { failed: 3, total: 3, landmarks_failed: true },
        error: rawError,
      })?.text,
    ).toBe('3 von 3 Gebieten sind fehlgeschlagen, dazu das Berechnen der Landmarken; die Gründe stehen unter Daten.')
  })

  it('resolves the plural param of a code wherever the message is shown', () => {
    const params = { failed: 2, total: 3 }
    const text = '2 von 3 Gebieten sind fehlgeschlagen; den Grund zeigen die Gebiete unter Daten.'
    expect(getRunMessage({ message_code: 'geodata.errors.areas_failed', params })?.text).toBe(text)
    expect(getRunNote({ status: 'completed', message_code: 'geodata.errors.areas_failed', params })?.text).toBe(text)
    expect(getRunMessage({ message_code: 'geodata.errors.landmarks_failed', params: { failures: 4 } })?.text).toMatch(
      /4-mal hintereinander/,
    )
  })

  it('words the progress and the failed cells of an offline map run', () => {
    expect(
      getRunMessage({ message_code: 'geodata.offline.progress', params: { done: 2, total: 9, cell: '6/33/22' } })?.text,
    ).toBe('Offline-Karte: 6/33/22 (2 von 9 erledigt)')
    expect(
      getRunMessage({ message_code: 'geodata.offline.progress', params: { done: 0, total: 9, cell: 'overview' } })
        ?.text,
    ).toBe('Offline-Karte: Übersicht (0 von 9 erledigt)')
    expect(
      getRunMessage({ message_code: 'geodata.errors.offline_cells_failed', params: { failed: 1, total: 9 } })?.text,
    ).toBe('1 von 9 Zellen der Offline-Karte ist fehlgeschlagen; den Grund zeigt die Offline-Karte unter Daten.')
    expect(
      getRunMessage({ message_code: 'geodata.errors.offline_cells_failed', params: { failed: 3, total: 9 } })?.text,
    ).toMatch(/^3 von 9 Zellen der Offline-Karte sind fehlgeschlagen/)
  })

  it('words an offline map run whose source could not be opened', () => {
    const failed = getFailure({
      message_code: 'geodata.errors.offline_source_unavailable',
      params: {},
      error:
        'offline map: source not usable, 1 requested parts missing or out of date, 0 cells failed for another reason: unreachable',
    })
    expect(failed?.text).toMatch(/^Die Quelle der Offline-Karte war nicht erreichbar/)
    expect(
      getFailure({ message_code: 'geodata.errors.offline_format_unsupported', params: {}, error: null })?.text,
    ).toMatch(/Aktualisiere Skadia/)
    expect(
      getRunNote({ status: 'completed', message_code: 'geodata.offline.move_unavailable', params: {} })?.text,
    ).toMatch(/bleibt auf ihrem bisherigen Stand/)
    for (const lng of ['de', 'en', 'fr', 'it', 'es']) {
      for (const code of [
        'geodata.errors.offline_source_unavailable',
        'geodata.errors.offline_format_unsupported',
        'geodata.offline.move_unavailable',
        'geodata.offline.move_unsupported',
      ]) {
        expect(i18n.exists(code, { lng }), `${lng} ${code}`).toBe(true)
      }
    }
  })

  it('labels the offline map task', () => {
    expect(getTaskLabel('geodata.offline_map')).toBe('Offline-Karte bauen')
    expect(getTaskDescription('geodata.offline_map')).toMatch(/^Lädt die Kartenkacheln/)
  })

  it('labels the fetch of trail closures and what it left out', () => {
    expect(getTaskLabel('geo_notices.digitize_the_planet')).toBe('Wegsperrungen abrufen')
    const params = { skipped: 1, unlicensed: 12, detail: 'House rules (Sample valley): 12' }
    expect(getRunMessage({ message_code: 'geo_notices_left_out', params })).toEqual({
      text: 'Nicht übernommen: Meldungen mit ungeprüfter Lizenz (12), unbrauchbare Einträge (1).',
      detail: 'House rules (Sample valley): 12',
    })
  })

  it.each([
    ['euregio', 'Lawinenberichte für Tirol, Südtirol und das Trentino abrufen'],
    ['carinthia', 'Lawinenberichte für Kärnten abrufen'],
    ['bavaria', 'Lawinenberichte für Bayern abrufen'],
    ['switzerland', 'Lawinenberichte für die Schweiz abrufen'],
  ])('labels the fetch of avalanche reports: %s', (source, label) => {
    expect(getTaskLabel(`geo_notices.avalanche_${source}`)).toBe(label)
    expect(getTaskDescription(`geo_notices.avalanche_${source}`)).toMatch(/^Fragt alle 15 Minuten/)
  })

  it('labels the gaps of avalanche reports', () => {
    const params = { regions: 2, reports: 1, detail: 'XX-01, XX-02' }
    expect(getRunMessage({ message_code: 'geo_notices_gaps', params })).toEqual({
      text: 'Lückenhaft: Gebiete ohne bekannte Grenzen (2), Berichte ohne lesbare Gefahrenstufe (1).',
      detail: 'XX-01, XX-02',
    })
  })

  it('names the area and the reason of a refused planned change', () => {
    const failure = getFailure({
      message_code: 'geodata.errors.planned_change_refused',
      params: {
        label: 'Europe',
        area_id: 'area-eu',
        kind: 'catalog',
        region_id: 'europe',
        reason: 'requirement_missing',
        feature: 'routing_brouter',
        requires: 'osm_data',
      },
      error: 'planned change of area area-eu: requirement missing',
    })
    expect(failure?.text).toBe(
      'Die geplante Änderung am Gebiet „Europa“ war nicht möglich. „Routenplanung (BRouter)“ braucht „Kartendaten“. Wähle „Kartendaten“ dazu oder entferne „Routenplanung (BRouter)“.',
    )
    expect(
      getFailure({
        message_code: 'geodata.errors.planned_change_refused',
        params: { label: 'My section', kind: 'bbox', reason: 'something_new' },
        error: null,
      })?.text,
    ).toBe(
      'Die geplante Änderung am Gebiet „My section“ war nicht möglich. Der Server hat sie abgelehnt, ohne einen bekannten Grund zu nennen.',
    )
  })

  it('never parses the stored error', () => {
    // A code at the start of the error is no message code: the general text stands, the error is the detail.
    expect(getFailure({ message_code: null, params: null, error: rawError })).toEqual({
      text: 'Der Lauf ist fehlgeschlagen. Die technische Meldung steht darunter.',
      detail: rawError,
    })
    // An engine code as the whole error is localized and needs no detail.
    expect(getFailure({ message_code: null, params: null, error: 'interrupted' })).toEqual({
      text: 'Unterbrochen, weil die Instanz beendet wurde',
      detail: null,
    })
    expect(getFailure({ message_code: 'timeout', params: {}, error: 'timeout' })).toEqual({
      text: 'Zeitlimit überschritten',
      detail: null,
    })
  })

  it('never lets a cleanup note stand for the failure', () => {
    const run = {
      status: 'failed',
      message_code: 'geodata.cleanup.files_kept',
      params: { cells: 'routing_tile/47_11', count: 1, detail: 'permission denied' },
      error: 'database unreachable',
    }
    expect(getFailure(run)).toEqual({
      text: 'Der Lauf ist fehlgeschlagen. Die technische Meldung steht darunter.',
      detail: 'database unreachable',
    })
    expect(getRunNote(run)?.text).toMatch(/^Eine Zelle konnte nicht gelöscht werden/)
    expect(
      getScheduleFailure(
        { last_message_code: 'geodata.cleanup.files_kept', last_params: run.params, last_error: 'timeout' },
        null,
      ),
    ).toEqual({ text: 'Zeitlimit überschritten', detail: null })
  })

  it('has the failure texts with their plural forms in every locale', () => {
    for (const lng of ['de', 'en', 'fr', 'it', 'es']) {
      for (const count of [0, 1, 2]) {
        expect(i18n.exists('geodata.errors.areas_failed', { lng, count }), `${lng} areas ${count}`).toBe(true)
        expect(i18n.exists('geodata.errors.landmarks_failed', { lng, count }), `${lng} landmarks ${count}`).toBe(true)
      }
      for (const count of [1, 2]) {
        expect(i18n.exists('geodata.errors.segments_not_replaced', { lng, count }), `${lng} segments ${count}`).toBe(
          true,
        )
        expect(i18n.exists('geodata.errors.areas_failedLandmarksToo', { lng, count }), `${lng} ${count}`).toBe(true)
      }
      expect(i18n.exists('tasks.messages.failedWithoutReason', { lng })).toBe(true)
    }
  })

  it('shows no note of a failed run that is its failure', () => {
    expect(getRunNote({ status: 'failed', message_code: 'timeout', params: {} })).toBeNull()
    expect(
      getRunNote({ status: 'completed', message_code: 'geodata.source_remove.file_kept', params: { source: 'x' } })
        ?.text,
    ).toMatch(/Kartendatei x/)
  })

  it('has a text for every note code in every locale', () => {
    for (const lng of ['de', 'en', 'fr', 'it', 'es']) {
      for (const [code, params] of [
        ['geodata.cleanup.skipped_desired', { count: 2, cells: 'a' }],
        ['geodata.cleanup.files_kept', { count: 2, cells: 'a' }],
        ['geodata.cleanup.intermediate_kept', { count: 2 }],
        ['geodata.cleanup.intermediate_changed', { count: 2 }],
        ['geodata.source_remove.file_kept', { source: 'a' }],
      ] as const) {
        expect(i18n.exists(code, { lng, ...params }), `${lng} ${code}`).toBe(true)
      }
    }
  })
})
