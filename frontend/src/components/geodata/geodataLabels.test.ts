import { beforeEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import {
  REGION_NAME_KEY_IDS,
  areaErrorText,
  areaName,
  earliestPlanDay,
  expertActionErrorText,
  featureHelp,
  formatDay,
  formatPlannedDay,
  geodataApiErrorText,
  planStepLabel,
  planWarningText,
  messageAreaName,
  offlineCellErrorText,
  plannedChangeNotification,
  plannedChangeText,
  regionName,
  stepLabel,
} from './geodataLabels'
import { ApiError } from '@/api/client'
import { addDays, dayIn } from '@/lib/accountDay'
import {
  BACKEND_API_ERROR_CODES,
  BACKEND_AREA_ERROR_CODES,
  BACKEND_OFFLINE_CELL_ERROR_CODES,
  BACKEND_PLAN_WARNINGS,
} from './geodataTestData'

const LANGUAGES = ['de', 'en', 'fr', 'it', 'es']
const label = (id: string) => ({ 'region-b': 'Region B', 'region-c': 'Region C' })[id] ?? id

describe('areaErrorText', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('localizes the pipeline failure codes of an import and an enrichment', () => {
    expect(areaErrorText({ code: 'osm.import.source_missing' })).toBe(
      'Die Kartendatei für den Import fehlt auf dem Server',
    )
    expect(areaErrorText({ code: 'osm.enrichment.empty_extent' })).toBe(
      'Anreichern nicht möglich: das Gebiet enthält keine Wege',
    )
    expect(areaErrorText({ code: 'osm.enrichment.spatial_failed', message: 'diagnostic' })).toBe(
      'Anreichern der Kartendaten fehlgeschlagen',
    )
  })

  it('explains every failure code of the area steps in German and English', async () => {
    const codes = [
      'step_unavailable',
      'volume_not_configured',
      'source_fetch_failed',
      'cells_failed',
      'segment_format_mismatch',
      'coverage_build_failed',
      'coverage_not_loaded',
      'routing_tiles_failed',
      'routing_rebuild_in_progress',
      'osm_remove_failed',
      'step_failed',
      'osm.enrichment.empty_extent',
    ]
    for (const lng of ['de', 'en']) {
      await i18n.changeLanguage(lng)
      for (const code of codes) {
        const text = areaErrorText({
          code,
          params: { failed: 3, volume: 'dem', got: 11, want: 10 },
          step: 'osm_import',
        })
        expect(text, `${lng}: ${code}`).not.toMatch(/Unbekannter Fehler|Unknown error|\{\{/)
        expect(text).not.toContain(code)
      }
    }
    expect(areaErrorText({ code: 'cells_failed', params: { failed: 1 } })).toContain('1 cell')
    expect(areaErrorText({ code: 'segment_format_mismatch', params: { failed: 2, got: 11, want: 10 } })).toContain(
      '2 routing segments have a different format (version 11)',
    )
    expect(areaErrorText({ code: 'segment_format_mismatch', params: { failed: 2, mixed_versions: true } })).toContain(
      '2 routing segments have incompatible formats',
    )
    expect(areaErrorText({ code: 'volume_not_configured', params: { volume: 'dem' } })).toContain('elevation')
  })

  it('resolves the message of a kept map file in every language', async () => {
    for (const lng of ['de', 'en', 'fr', 'it', 'es']) {
      await i18n.changeLanguage(lng)
      expect(i18n.exists('geodata.source_remove.file_kept'), lng).toBe(true)
    }
  })

  it('falls back to the diagnostic message, then the code, for unknown codes', () => {
    expect(areaErrorText({ code: 'osm.import.future_code', message: 'boom' })).toBe('Fehler: boom')
    expect(areaErrorText({ code: 'osm.import.future_code' })).toBe('Unbekannter Fehler osm.import.future_code')
  })

  it('has a text for every area error code of the backend in every language', async () => {
    for (const lng of LANGUAGES) {
      await i18n.changeLanguage(lng)
      for (const code of BACKEND_AREA_ERROR_CODES) {
        for (const step of ['osm_import', null]) {
          const text = areaErrorText({
            code,
            step,
            params: {
              failed: 2,
              volume: 'dem',
              free_bytes: 1024 ** 3,
              limit_seconds: 7200,
              missing: [{ volumes: ['osm'], bytes: 1024 ** 3 }],
            },
            message: 'diagnostic',
          })
          expect(text, `${lng}: ${code} (${step})`).not.toMatch(/diagnostic|\{\{|undefined/)
          expect(text, `${lng}: ${code}`).not.toContain(code)
        }
      }
    }
  })

  it('names the generic import failure and the free space at a disk stop', () => {
    expect(areaErrorText({ code: 'osm.import.failed', message: 'osm import failed' })).toBe(
      'Import der Kartendaten fehlgeschlagen. Details stehen im Server-Log.',
    )
    expect(areaErrorText({ code: 'disk_low', params: { free_bytes: 3 * 1024 ** 3 } })).toBe(
      'Gestoppt, weil der Speicherplatz knapp wurde (noch 3 GB frei)',
    )
  })

  it('advises raising or switching off the time limit after a timeout', () => {
    expect(areaErrorText({ code: 'timeout', params: { limit_seconds: 38 * 3600 } })).toBe(
      'Zeitlimit (38 h) überschritten. Erhöhe unter Aufgaben das Zeitlimit für Kartenarbeit oder schalte es ab (0), dann „Erneut versuchen“.',
    )
  })

  it('leaves out an unknown step instead of naming it in a sentence', () => {
    expect(areaErrorText({ code: 'interrupted' })).toBe('Unterbrochen')
    expect(areaErrorText({ code: 'step_failed' })).toBe('Ein Schritt ist fehlgeschlagen. Details stehen im Server-Log.')
    expect(areaErrorText({ code: 'interrupted', step: 'osm_import' })).toBe('Unterbrochen bei Kartendaten importieren')
  })
})

describe('offlineCellErrorText', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('has a text for every cell error code of the offline map in every language', async () => {
    for (const lng of LANGUAGES) {
      await i18n.changeLanguage(lng)
      for (const code of BACKEND_OFFLINE_CELL_ERROR_CODES) {
        for (const params of [
          null,
          { bytes: 1024 ** 3, free_bytes: 1024 ** 3, limit_seconds: 7200, version: '5.0.0', supported: 4 },
        ]) {
          const text = offlineCellErrorText({ code, params, message: 'diagnostic' })
          expect(text, `${lng}: ${code}`).not.toMatch(/diagnostic|\{\{|undefined/)
          expect(text, `${lng}: ${code}`).not.toContain(code)
        }
      }
    }
  })

  it('names the figures a cell recorded', () => {
    expect(offlineCellErrorText({ code: 'insufficient_disk', params: { bytes: 2 * 1024 ** 3 } })).toBe(
      'Nicht genug Speicherplatz für die Zelle: es fehlen 2 GB. Jeder automatische Versuch prüft erneut.',
    )
    expect(offlineCellErrorText({ code: 'schema_mismatch', params: { version: '5.0.0', supported: 4 } })).toMatch(
      /Kachelschema 5\.0\.0.*Hauptversion 4/,
    )
    expect(offlineCellErrorText({ code: 'timeout', params: { limit_seconds: 3600 } })).toMatch(/Zeitlimit \(60 min\)/)
  })

  it('falls back to the diagnostic message, then the code, for unknown codes', () => {
    expect(offlineCellErrorText({ code: 'future_code', message: 'boom' })).toBe('Fehler: boom')
    expect(offlineCellErrorText({ code: 'future_code' })).toBe('Unbekannter Fehler future_code')
  })
})

describe('planWarningText', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('has a text for every plan warning of the backend in every language', async () => {
    for (const lng of LANGUAGES) {
      await i18n.changeLanguage(lng)
      for (const w of BACKEND_PLAN_WARNINGS) {
        const text = planWarningText(w, label)
        expect(text, `${lng}: ${w.code}`).not.toMatch(/\{\{|undefined|region-[bc]/)
        expect(text, `${lng}: ${w.code}`).not.toContain(w.code)
      }
    }
  })

  it('names the other areas of a shared map file and shared cells', () => {
    expect(
      planWarningText({ code: 'source_shared', params: { area: 'region-b', source: 'x', areas: ['region-c'] } }, label),
    ).toBe('Region B: Die Kartendatei bleibt erhalten, weil Region C sie nutzt.')
    expect(
      planWarningText(
        { code: 'shared_cells', params: { area: 'region-b', kind: 'coverage_cell', areas: ['region-c', 'x'] } },
        label,
      ),
    ).toBe('Region B: Zellen, die auch Region C und x nutzt, werden neu gebaut.')
  })
})

describe('geodataApiErrorText', () => {
  it('has a text for every error code of the geodata admin API in every language', async () => {
    for (const lng of LANGUAGES) {
      await i18n.changeLanguage(lng)
      for (const code of BACKEND_API_ERROR_CODES) {
        const err = new ApiError(409, '', { error: code, message: 'diagnostic' })
        expect(i18n.exists(`geodata.apiErrors.${code}`), `${lng}: ${code}`).toBe(true)
        expect(geodataApiErrorText(err)).not.toBe(i18n.t('geodata.apiErrors.unexpected'))
      }
    }
    await i18n.changeLanguage('de')
  })
})

describe('offline map API errors', () => {
  it('names the range of the detail level and the reason an offline map cannot be added', () => {
    expect(
      geodataApiErrorText(new ApiError(422, '', { error: 'offline_detail_invalid', details: { min: 7, max: 15 } })),
    ).toBe('Die Detailstufe muss zwischen 7 und 15 liegen.')
    expect(
      geodataApiErrorText(
        new ApiError(422, '', { error: 'offline_unavailable', details: { reason: 'store_unwritable' } }),
      ),
    ).toBe(
      'Die Offline-Karte lässt sich derzeit nicht hinzufügen: Der Speicher der Offline-Karte ist nicht beschreibbar.',
    )
    expect(
      geodataApiErrorText(
        new ApiError(503, '', { error: 'offline_upstream_unavailable', details: { reason: 'timeout' } }),
      ),
    ).toBe('Die Größe lässt sich nicht berechnen: die Quelle hat zu lange nicht geantwortet.')
  })

  it('explains that an area beyond the map projection has no offline map', () => {
    expect(geodataApiErrorText(new ApiError(422, '', { error: 'offline_no_cells' }))).toBe(
      'Das Gebiet liegt vollständig jenseits von ±85,05° Breite, dem Bereich der Karte. Dafür gibt es keine Offline-Karte.',
    )
  })
})

describe('segment mode in texts', () => {
  it('names the features of a refused requirement, as the build mode answers it', () => {
    const err = new ApiError(422, '', {
      error: 'requirement_missing',
      message: 'x',
      details: { feature: 'routing_brouter', requires: 'osm_data' },
    })
    expect(geodataApiErrorText(err)).toBe(
      '„Routenplanung (BRouter)“ braucht „Kartendaten“. Wähle „Kartendaten“ dazu oder entferne „Routenplanung (BRouter)“.',
    )
    // Without details the generic text stays.
    expect(geodataApiErrorText(new ApiError(422, '', { error: 'requirement_missing' }))).toBe(
      'Eine gewählte Funktion braucht eine weitere, die fehlt.',
    )
  })

  it('says where routing segments come from in each mode', () => {
    expect(featureHelp('routing_brouter')).toBe('Routing-Segmente werden heruntergeladen.')
    expect(featureHelp('routing_brouter', 'download')).toBe('Routing-Segmente werden heruntergeladen.')
    expect(featureHelp('routing_brouter', 'build')).toMatch(/^Routing-Segmente werden auf diesem Server/)
    // Other features have one help in both modes.
    expect(featureHelp('osm_data', 'build')).toBe(featureHelp('osm_data'))
  })
})

describe('expertActionErrorText', () => {
  it('names a job of the same type that already runs, else the server message', () => {
    const busy = new ApiError(409, '', {
      error: 'geodata job already running',
      error_code: 'admin.jobs.already_running',
      message_code: 'admin.jobs.already_running',
      params: { job_type: 'tile_build' },
    })
    expect(expertActionErrorText(busy)).toBe('Job läuft bereits')
    expect(expertActionErrorText(new ApiError(503, '', { error: 'routing not configured' }))).toBe(
      'Fehler: routing not configured',
    )
    expect(expertActionErrorText(new Error('network'))).toBe('Unerwarteter Fehler. Bitte versuche es erneut.')
  })
})

describe('regionName', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('names keyed entries by their text in every language', async () => {
    for (const lng of LANGUAGES) {
      await i18n.changeLanguage(lng)
      for (const id of REGION_NAME_KEY_IDS) {
        expect(i18n.exists(`geodata.regions.${id}`), `${lng}: ${id}`).toBe(true)
        expect(regionName({ id, name: 'Upstream' }), `${lng}: ${id}`).not.toBe('Upstream')
      }
    }
  })

  it('names a single-ISO entry by the region name of the UI language', async () => {
    const austria = { id: 'austria', iso: ['AT'], name: 'Austria', label: 'Österreich' }
    expect(regionName(austria)).toBe('Österreich')
    await i18n.changeLanguage('fr')
    expect(regionName(austria)).toBe('Autriche')
    expect(regionName({ id: 'south-africa', iso: ['ZA'], name: 'South Africa (includes Lesotho)' })).toBe(
      'Afrique du Sud et Lesotho',
    )
    await i18n.changeLanguage('it')
    expect(regionName({ id: 'europe', name: 'Europe' })).toBe('Europa')
  })

  it('falls back to the upstream name, then the server label, then the id', () => {
    expect(regionName({ id: 'bayern', iso: [], name: 'Bayern', label: 'Bavaria' })).toBe('Bayern')
    expect(regionName({ id: 'x-region', iso: ['AA', 'BB'], label: 'Label' })).toBe('Label')
    expect(regionName({ id: 'x-region' })).toBe('x-region')
  })
})

describe('areaName', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  it('localizes a catalogue area while its label is the catalogue default', () => {
    expect(
      areaName({ kind: 'catalog', label: 'Österreich', region_id: 'austria', label_default: true, iso: ['AT'] }),
    ).toBe('Austria')
    // Absent flag counts as default; ISO codes may come from the catalogue entry.
    expect(areaName({ kind: 'catalog', label: 'Österreich', region_id: 'austria' }, { iso: ['AT'] })).toBe('Austria')
    expect(areaName({ kind: 'catalog', label: 'Golfstaaten', region_id: 'gcc-states' })).toBe('Gulf States')
  })

  it('keeps a renamed label, a rectangle label and an area without catalogue id', () => {
    expect(areaName({ kind: 'catalog', label: 'Home', region_id: 'austria', label_default: false, iso: ['AT'] })).toBe(
      'Home',
    )
    expect(areaName({ kind: 'bbox', label: 'Dolomiten', region_id: null })).toBe('Dolomiten')
    expect(areaName({ kind: 'catalog', label: 'Region A' })).toBe('Region A')
    // Without ISO codes and key, the stored label stays.
    expect(areaName({ kind: 'catalog', label: 'Österreich', region_id: 'austria' })).toBe('Österreich')
  })
})

describe('step labels', () => {
  it('names the extract step in every language', async () => {
    for (const lng of LANGUAGES) {
      await i18n.changeLanguage(lng)
      expect(stepLabel('osm_extract'), lng).not.toBe('osm_extract')
      expect(planStepLabel('osm_extract'), lng).toBe(stepLabel('osm_extract'))
    }
    await i18n.changeLanguage('de')
    expect(stepLabel('osm_extract')).toBe('Ausschnitt erstellen')
  })
})

describe('source_gone', () => {
  it('names the area and the region in the plan warning and explains the error', async () => {
    await i18n.changeLanguage('de')
    expect(planWarningText({ code: 'source_gone', params: { area: 'region-b', source: 'region-c' } }, label)).toBe(
      'Region B: Die Region Region C wird nicht mehr angeboten. Die vorhandenen Daten bleiben, werden aber nicht mehr aktualisiert. Ersetze das Gebiet durch ein Rechteck oder eine andere Region.',
    )
    expect(areaErrorText({ code: 'source_gone', params: { area: 'region-b', source: 'region-c' } })).toContain(
      'nicht mehr angeboten',
    )
  })
})

describe('planned changes', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('names a feature delta, automatic updates and a removal', () => {
    expect(plannedChangeText({ add_features: ['elevation'], remove_features: ['routing_brouter', 'coverage'] })).toBe(
      'Höhendaten hinzufügen und Routenplanung (BRouter) und Umgebungsdaten entfernen',
    )
    expect(plannedChangeText({ auto_update: false })).toBe('automatische Updates ausschalten')
    expect(plannedChangeText({ delete: true, add_features: ['elevation'] })).toBe('Gebiet entfernen')
    expect(plannedChangeText({ offline_detail: 12 })).toBe('Detailstufe der Offline-Karte auf Stufe 12 setzen')
    expect(plannedChangeText({ add_features: ['offline_map'], offline_detail: 11 })).toBe(
      'Offline-Karte hinzufügen und Detailstufe der Offline-Karte auf Stufe 11 setzen',
    )
    expect(plannedChangeText({ add_features: null, remove_features: null, auto_update: null })).toBe('')
  })

  it('counts the days in the zone of the tasks', () => {
    // 23:30 UTC is already the next day in Berlin.
    const now = new Date('2026-12-08T23:30:00Z')
    expect(dayIn(now, 'UTC')).toBe('2026-12-08')
    expect(dayIn(now, 'Europe/Berlin')).toBe('2026-12-09')
    expect(earliestPlanDay(now, 'Europe/Berlin')).toBe('2026-12-10')
    expect(earliestPlanDay(now, 'Not/AZone')).toBe(addDays(dayIn(now), 1))
    expect(addDays('2026-12-31', 1)).toBe('2027-01-01')
    expect(formatDay('2027-07-15')).toBe('15.07.2027')
  })

  it('shows the day of a planned change in the zone of the tasks, with the year only when it differs', () => {
    const now = new Date('2027-03-01T12:00:00Z')
    // 00:00 in Berlin is 22:00 UTC of the day before.
    expect(formatPlannedDay('2027-07-14T22:00:00Z', 'Europe/Berlin', now)).toBe('15.07.')
    expect(formatPlannedDay('2027-12-31T23:00:00Z', 'Europe/Berlin', now)).toBe('01.01.2028')
  })

  it('localizes the notifications of an applied and a skipped change in every language', async () => {
    const params = { label: 'Region B', add_features: ['elevation'], remove_features: [], auto_update: null }
    expect(plannedChangeNotification('notifications.geodata.plannedChangeApplied', params)).toEqual({
      title: 'Geplante Änderung ausgeführt: Region B',
      body: 'Änderung: Höhendaten hinzufügen.',
    })
    // Only a requested run applies the change in the background.
    expect(
      plannedChangeNotification('notifications.geodata.plannedChangeApplied', { ...params, run_requested: true }),
    ).toEqual({
      title: 'Geplante Änderung ausgeführt: Region B',
      body: 'Änderung: Höhendaten hinzufügen. Sie wird im Hintergrund angewendet.',
    })
    // A change of the detail level alone is a change.
    expect(
      plannedChangeNotification('notifications.geodata.plannedChangeApplied', {
        label: 'Region B',
        add_features: [],
        remove_features: [],
        auto_update: null,
        offline_detail: 12,
      }),
    ).toEqual({
      title: 'Geplante Änderung ausgeführt: Region B',
      body: 'Änderung: Detailstufe der Offline-Karte auf Stufe 12 setzen.',
    })
    // The effective change was empty: the area already had that state.
    expect(
      plannedChangeNotification('notifications.geodata.plannedChangeApplied', {
        label: 'Region B',
        add_features: [],
        remove_features: [],
        auto_update: null,
        run_requested: false,
      })?.body,
    ).toBe('Das Gebiet hatte diesen Stand schon, es war nichts zu ändern.')
    expect(
      plannedChangeNotification('notifications.geodata.plannedChangeSkipped', {
        label: 'Region B',
        delete: true,
        reason: 'area_gone',
      }),
    ).toEqual({
      title: 'Geplante Änderung übersprungen: Region B',
      body: 'Das Gebiet gibt es nicht mehr. Geplant war: Gebiet entfernen.',
    })
    expect(plannedChangeNotification('notifications.jobs.failed', params)).toBeNull()
    for (const lang of LANGUAGES) {
      await i18n.changeLanguage(lang)
      for (const reason of ['area_gone', 'area_deleting', 'something_new']) {
        const n = plannedChangeNotification('notifications.geodata.plannedChangeSkipped', {
          label: 'Region B',
          remove_features: ['coverage'],
          reason,
        })
        expect(n?.title).toContain('Region B')
        expect(n?.body).not.toMatch(/notifications\.|\{\{/)
      }
      for (const [reason, extra] of [
        ['requirement_missing', { feature: 'routing_brouter', requires: 'osm_data' }],
        ['feature_not_offered', { feature: 'coverage' }],
        ['confirm_required', {}],
        ['something_new', {}],
      ] as const) {
        const n = plannedChangeNotification('notifications.geodata.plannedChangeFailed', {
          label: 'Region B',
          add_features: ['coverage'],
          reason,
          ...extra,
        })
        expect(n?.title).toContain('Region B')
        expect(n?.body).not.toMatch(/notifications\.|geodata\.|\{\{/)
      }
    }
  })

  it('names the reason of a refused planned change with its features', () => {
    expect(
      plannedChangeNotification('notifications.geodata.plannedChangeFailed', {
        label: 'Region B',
        kind: 'bbox',
        reason: 'requirement_missing',
        feature: 'routing_brouter',
        requires: 'osm_data',
        add_features: ['routing_brouter'],
      }),
    ).toEqual({
      title: 'Geplante Änderung nicht möglich: Region B',
      body: '„Routenplanung (BRouter)“ braucht „Kartendaten“. Wähle „Kartendaten“ dazu oder entferne „Routenplanung (BRouter)“. Geplant war: Routenplanung (BRouter) hinzufügen.',
    })
  })

  it('shows the localized name of a catalogue area in the notifications, a renamed one as named', () => {
    const base = { kind: 'catalog', region_id: 'europe', add_features: ['elevation'] }
    expect(
      plannedChangeNotification('notifications.geodata.plannedChangeApplied', { ...base, label: 'Europe' })?.title,
    ).toBe('Geplante Änderung ausgeführt: Europa')
    // A country is named by its ISO code when the params carry it.
    expect(messageAreaName({ kind: 'catalog', region_id: 'europe/germany', label: 'Germany', iso: ['de'] })).toBe(
      'Deutschland',
    )
    expect(
      plannedChangeNotification('notifications.geodata.plannedChangeSkipped', {
        ...base,
        label: 'Holiday',
        label_default: false,
        reason: 'area_gone',
      })?.title,
    ).toBe('Geplante Änderung übersprungen: Holiday')
    expect(messageAreaName({ label: 'My section', kind: 'bbox', region_id: null })).toBe('My section')
  })
})
