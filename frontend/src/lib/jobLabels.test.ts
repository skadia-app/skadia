import { beforeEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import {
  getJobMessageLabel,
  getJobPhaseLabel,
  getJobRowPhaseLabel,
  getJobStatusLabel,
  getJobTypeLabel,
  getJobNotificationTitle,
  JOB_TYPE_LABEL_KEYS,
} from './jobLabels'
import type { ActiveJob } from '@/api/jobs'

const baseJob: ActiveJob = {
  id: 'job-1',
  job_type: 'garmin_import',
  status: 'completed',
  progress_current: 0,
  progress_total: 0,
  started_at: '2026-05-31T00:00:00Z',
}

describe('jobLabels', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('returns localized labels for known job types', async () => {
    expect(getJobTypeLabel('garmin_import')).toBe('Garmin-Import')
    expect(getJobTypeLabel('lift_recompute')).toBe('Lift-Erkennung neu berechnen')
    expect(getJobTypeLabel('geodata.offline_map')).toBe('Offline-Karte')

    await i18n.changeLanguage('en')

    expect(getJobTypeLabel('garmin_import')).toBe('Garmin import')
    expect(getJobTypeLabel('lift_recompute')).toBe('Recompute lift detection')
  })

  it('has catalog entries for every mapped job type', async () => {
    for (const locale of ['de', 'en', 'fr', 'it', 'es']) {
      await i18n.changeLanguage(locale)
      for (const labelKey of Object.values(JOB_TYPE_LABEL_KEYS)) {
        expect(i18n.exists(`jobs.type.${labelKey}`), `${locale}: jobs.type.${labelKey}`).toBe(true)
      }
    }
  })

  it('labels the single recompute and the assistant refresh apart from the bulk recompute', async () => {
    expect(getJobTypeLabel('activity_recompute')).toBe('Aktivität neu berechnen')
    expect(getJobTypeLabel('activity_derived_refresh')).toBe('Ausrüstungs- und Liftdaten aktualisieren')
    expect(getJobTypeLabel('activity_recompute_all')).toBe('Aktivitäten neu berechnen')

    await i18n.changeLanguage('en')

    expect(getJobTypeLabel('activity_derived_refresh')).toBe('Update gear and lift data')
  })

  it('labels the value plausibility job types', async () => {
    expect(getJobTypeLabel('counting_refresh')).toBe('Statistiken aktualisieren')
    expect(getJobTypeLabel('value_check')).toBe('Wertprüfung')
    expect(getJobTypeLabel('stream_recompute')).toBe('Verlaufsdaten neu berechnen')
    expect(getJobTypeLabel('activity_sport_changes')).toBe('Werte nach Sportwechsel aktualisieren')
    expect(getJobTypeLabel('recording_group_sports')).toBe('Sportarten in Aufnahmegruppen abgleichen')
    expect(getJobTypeLabel('value_transition')).toBe('Wert umstellen')
    expect(getJobTypeLabel('value_bulk')).toBe('Werte gesammelt bearbeiten')
    expect(getJobTypeLabel('segment_effort_zones')).toBe('Segmentzeiten mit privaten Zonen abgleichen')

    await i18n.changeLanguage('en')

    expect(getJobTypeLabel('value_bulk')).toBe('Bulk value changes')
  })

  it('labels unknown job types without exposing backend codes', async () => {
    expect(getJobTypeLabel('unknown_private_job')).toBe('Hintergrundjob')

    await i18n.changeLanguage('en')

    expect(getJobTypeLabel('unknown_private_job')).toBe('Background job')
  })

  it('labels visible task job types and falls back to system maintenance for hidden ones', () => {
    expect(getJobTypeLabel('geodata.osm_update')).toBe('Kartendaten aktualisieren')
    expect(getJobTypeLabel('geodata.reconcile')).toBe('Geodaten-Gebiete anwenden')
    expect(getJobTypeLabel('geodata.refresh')).toBe('Geodaten aktualisieren')
    expect(getJobTypeLabel('maintenance.purge_deleted_users')).toBe('Gelöschte Konten endgültig entfernen')
    expect(getJobTypeLabel('osm_delete')).toBe('OSM-Region löschen')
    expect(getJobTypeLabel('maintenance.token_cleanup')).toBe('Systemwartung')
    expect(getJobTypeLabel('maintenance.some_future_task')).toBe('Systemwartung')
  })

  it('labels unknown job status and phase values without exposing backend codes', () => {
    expect(getJobStatusLabel('paused')).toBe('Unbekannter Status')
    expect(getJobPhaseLabel('private_backend_phase')).toBe('Unbekannte Phase')
  })

  it('labels known backend phases instead of treating them as unknown', () => {
    expect(getJobPhaseLabel('tiles')).toBe('Tiles erstellen')
    expect(getJobPhaseLabel('coverage')).toBe('Umgebungsdaten erstellen')
    expect(getJobPhaseLabel('dem_download')).toBe('DEM herunterladen')
    expect(getJobPhaseLabel('Multisport')).toBe('Multisport wird verarbeitet')
    expect(getJobPhaseLabel('Zusammenfassen')).toBe('Zusammenfassen')
    expect(getJobPhaseLabel('region_1_europe_alps')).toBe('Region wird verarbeitet')
    expect(getJobPhaseLabel('brouter_OsmFastCutter')).toBe('BRouter wird verarbeitet')
    expect(getJobPhaseLabel('landmarks: distance valleys')).toBe('Vorberechnung der Landmarken')
    expect(getJobPhaseLabel('data_import_files')).toBe('Importiere Dateien')
    expect(getJobPhaseLabel('data_import_phase_3')).toBe('Importiere Phase 3')
    expect(getJobPhaseLabel('Disziplin 1/3')).toBe('Disziplin wird verarbeitet')
    expect(getJobPhaseLabel('source_fetch')).toBe('Kartendatei laden')
    expect(getJobPhaseLabel('coverage_build')).toBe('Umgebungsdaten')
    expect(getJobPhaseLabel('unknown')).toBe('Unbekannte Phase')
  })

  it('formats completion notifications without exposing unknown job type codes', async () => {
    const failedUnknownJob = { ...baseJob, job_type: 'unknown_private_job', status: 'failed' as const }

    expect(getJobNotificationTitle(baseJob)).toBe('Garmin-Import abgeschlossen')
    expect(getJobNotificationTitle(failedUnknownJob)).toBe('Hintergrundjob fehlgeschlagen')

    await i18n.changeLanguage('en')

    expect(getJobNotificationTitle({ ...baseJob, entity_name: 'Morning Ride' })).toBe(
      'Garmin import - Morning Ride completed',
    )
    expect(getJobNotificationTitle(failedUnknownJob)).toBe('Background job failed')
    expect(getJobStatusLabel('failed')).toBe('Failed')
  })

  it('formats structured admin job messages without exposing unknown backend codes', async () => {
    expect(
      getJobMessageLabel({
        ...baseJob,
        message_code: 'admin.osm.update.patch_failed',
        params: { region_id: 'europe_alps' },
      }),
    ).toBe('OSM-Update-Patch für europe_alps fehlgeschlagen')
    expect(getJobMessageLabel({ ...baseJob, message_code: 'admin.private.raw_code' })).toBeNull()
    // A code whose plural follows another param than count reads the same as in the tasks view.
    expect(
      getJobMessageLabel({ ...baseJob, message_code: 'geodata.errors.areas_failed', params: { failed: 1, total: 2 } }),
    ).toBe('1 von 2 Gebieten ist fehlgeschlagen; den Grund zeigt das Gebiet unter Daten.')
    // A message with plural forms only: the count picks the form, the detail stays out.
    expect(
      getJobMessageLabel({
        ...baseJob,
        message_code: 'geodata.cleanup.files_kept',
        params: { cells: 'a, b', count: 2, detail: 'permission denied' },
      }),
    ).toBe('2 Zellen konnten nicht gelöscht werden; der nächste Lauf versucht es erneut: a, b')

    await i18n.changeLanguage('en')

    expect(
      getJobMessageLabel({
        ...baseJob,
        message_code: 'admin.osm.update.completed',
        params: { region_id: 'europe_alps', sequence_number: 123 },
      }),
    ).toBe('OSM update for europe_alps completed')
    expect(
      getJobNotificationTitle({
        ...baseJob,
        status: 'failed',
        message_code: 'admin.osm.update.region_not_in_catalog',
        params: { region_id: 'europe_alps' },
      }),
    ).toBe('OSM update region europe_alps is not in the catalog')
  })

  it('labels the cancelled status and the value check preview phase in all locales', async () => {
    const expected: Record<string, [string, string]> = {
      de: ['Abgebrochen', 'Vorschau'],
      en: ['Cancelled', 'Preview'],
      fr: ['Annulé', 'Aperçu'],
      it: ['Annullato', 'Anteprima'],
      es: ['Cancelado', 'Vista previa'],
    }
    for (const [locale, [status, phase]] of Object.entries(expected)) {
      await i18n.changeLanguage(locale)
      expect(getJobStatusLabel('cancelled'), locale).toBe(status)
      expect(getJobPhaseLabel('value_check_preview'), locale).toBe(phase)
    }
  })

  it('names the value check preview phase in job rows and not a general phase', async () => {
    await i18n.changeLanguage('de')
    expect(getJobRowPhaseLabel({ status: 'completed', phase: 'value_check_preview' })).toBe('Vorschau')
    expect(getJobRowPhaseLabel({ status: 'running', phase: 'download' })).toBeNull()
    expect(getJobRowPhaseLabel({ status: 'running', phase: undefined })).toBeNull()
  })

  it('says in a job row that a running job waits for map data, in all locales', async () => {
    const labels = new Set<string>()
    for (const locale of ['de', 'en', 'fr', 'it', 'es']) {
      await i18n.changeLanguage(locale)
      const label = getJobRowPhaseLabel({ status: 'running', phase: 'waiting_for_map_data' })
      expect(label, locale).not.toBe(i18n.t('jobs.phase.unknownCode'))
      labels.add(label ?? '')
      expect(getJobRowPhaseLabel({ status: 'cancelled', phase: 'waiting_for_map_data' })).toBeNull()
    }
    expect(labels.size).toBe(5)
  })

  it('distinguishes the recording comparison job from its running phases in all locales', async () => {
    const labels = new Set<string>()
    for (const locale of ['de', 'en', 'fr', 'it', 'es']) {
      await i18n.changeLanguage(locale)
      const job = getJobTypeLabel('fusion_queue_compute')
      expect(job, locale).not.toBe(i18n.t('jobs.type.unknownCode'))
      labels.add(job)
      for (const phase of ['fusion_full_check', 'fusion_change_check'] as const) {
        const label = getJobRowPhaseLabel({ status: 'running', phase })
        expect(label, locale).not.toBe(i18n.t('jobs.phase.unknownCode'))
        labels.add(label ?? '')
        expect(getJobRowPhaseLabel({ status: 'completed', phase })).toBeNull()
      }
    }
    expect(labels.size).toBe(15)
  })
})
