import { beforeEach, describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { i18n } from '@/i18n/i18n'
import { localizeNotification, type NotificationItem } from './NotificationCenter'

describe('localizeNotification', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('uses structured notification keys when present', async () => {
    const item: NotificationItem = {
      id: 'n1',
      category: 'job',
      title: 'Legacy title',
      body: 'Legacy body',
      read: false,
      created_at: '2026-05-31T00:00:00Z',
      data: {
        key: 'notifications.jobs.completed',
        params: { jobType: 'garmin_import', entityName: 'Morning Ride' },
      },
    }

    expect(localizeNotification(item)).toEqual({
      title: 'Garmin-Import - Morning Ride abgeschlossen',
      body: null,
    })

    await i18n.changeLanguage('en')

    expect(localizeNotification(item).title).toBe('Garmin import - Morning Ride completed')
  })

  it.each([
    [1, '1 Segment ist jetzt privat'],
    [3, '3 Segmente sind jetzt privat'],
  ])('names how many segments a private zone hid (%i)', (count, title) => {
    const item: NotificationItem = {
      id: 'n-privacy',
      category: 'privacy',
      title: 'Segments are private now',
      read: false,
      created_at: '2026-12-01T00:00:00Z',
      data: { key: 'notifications.privacy.segmentsHidden', params: { count } },
    }
    expect(localizeNotification(item).title).toBe(title)
    expect(localizeNotification(item).body).toContain('deiner privaten Zonen')
  })

  it('keeps legacy rendered title and body as fallback', () => {
    const item: NotificationItem = {
      id: 'n2',
      category: 'custom',
      title: 'Custom rule',
      body: 'User-authored text',
      read: true,
      created_at: '2026-05-31T00:00:00Z',
    }

    expect(localizeNotification(item)).toEqual({
      title: 'Custom rule',
      body: 'User-authored text',
    })
  })

  it('does not use empty defaultValue while resolving structured notification keys', async () => {
    const source = readFileSync(resolve(process.cwd(), 'src/components/NotificationCenter.tsx'), 'utf8')
    const item: NotificationItem = {
      id: 'n-missing-key',
      category: 'custom',
      title: 'Legacy fallback title',
      body: 'Legacy fallback body',
      read: true,
      created_at: '2026-05-31T00:00:00Z',
      data: {
        key: 'notifications.unknownBackendKey',
        params: { code: 'raw_backend_code' },
      },
    }

    expect(source).not.toContain('defaultValue')
    expect(localizeNotification(item)).toEqual({
      title: 'Legacy fallback title',
      body: 'Legacy fallback body',
    })
    await i18n.changeLanguage('en')
    expect(localizeNotification(item).title).toBe('Legacy fallback title')
  })

  it('localizes structured OSM import notifications', async () => {
    const partialFailure: NotificationItem = {
      id: 'n3',
      category: 'warning',
      title: 'Legacy partial failure title',
      body: 'Legacy partial failure body',
      read: false,
      created_at: '2026-05-31T00:00:00Z',
      data: {
        key: 'notifications.osmImport.partialFailure',
        params: { succeeded: 2, total: 3, failedRegions: 'europe_alps' },
      },
    }
    const databaseIssue: NotificationItem = {
      id: 'n4',
      category: 'error',
      title: 'Legacy database issue title',
      body: 'Legacy database issue body',
      read: false,
      created_at: '2026-05-31T00:00:00Z',
      data: {
        key: 'notifications.osmImport.databaseIssue',
        params: { region: 'Alpen', error: 'XX0' },
      },
    }

    expect(localizeNotification(partialFailure)).toEqual({
      title: 'OSM-Import teilweise fehlgeschlagen',
      body: '2/3 Regionen importiert. Fehlgeschlagen: europe_alps',
    })
    expect(localizeNotification(databaseIssue)).toEqual({
      title: 'Datenbankproblem beim OSM-Import',
      body: 'Region Alpen: XX0',
    })

    await i18n.changeLanguage('en')

    expect(localizeNotification(partialFailure)).toEqual({
      title: 'OSM import partially failed',
      body: 'Imported 2/3 regions. Failed: europe_alps',
    })
    expect(localizeNotification(databaseIssue)).toEqual({
      title: 'Database issue during OSM import',
      body: 'Region Alpen: XX0',
    })
  })

  it('localizes automation rule notification frames while preserving rule text', async () => {
    const item: NotificationItem = {
      id: 'n5',
      category: 'rule',
      title: 'Legacy rule title',
      body: 'Legacy rule body',
      read: false,
      created_at: '2026-05-31T00:00:00Z',
      data: {
        key: 'notifications.automation.ruleNotification',
        params: { ruleName: 'Pendeln', message: 'Markiert als Arbeitsweg' },
      },
    }

    expect(localizeNotification(item)).toEqual({
      title: 'Automatisierungsregel: Pendeln',
      body: 'Markiert als Arbeitsweg',
    })

    await i18n.changeLanguage('en')

    expect(localizeNotification(item)).toEqual({
      title: 'Automation rule: Pendeln',
      body: 'Markiert als Arbeitsweg',
    })
  })

  it('localizes pluralized fusion candidate notifications across languages', async () => {
    const single: NotificationItem = {
      id: 'n6',
      category: 'fusion',
      title: '1 new fusion candidate found',
      body: '',
      read: false,
      created_at: '2026-12-06T00:00:00Z',
      data: {
        key: 'notifications.fusion.candidatesFound',
        params: { count: 1 },
      },
    }
    const multiple: NotificationItem = {
      ...single,
      id: 'n7',
      data: {
        key: 'notifications.fusion.candidatesFound',
        params: { count: 3 },
      },
    }

    expect(localizeNotification(single)).toEqual({
      title: '1 möglicher Fusionskandidat gefunden',
      body: 'Prüfe deine Aktivitäten auf doppelt aufgezeichnete Touren.',
    })
    expect(localizeNotification(multiple)).toEqual({
      title: '3 mögliche Fusionskandidaten gefunden',
      body: 'Prüfe deine Aktivitäten auf doppelt aufgezeichnete Touren.',
    })

    await i18n.changeLanguage('en')

    expect(localizeNotification(single)).toEqual({
      title: '1 possible fusion candidate found',
      body: 'Review your activities for duplicate multi-device recordings.',
    })
    expect(localizeNotification(multiple)).toEqual({
      title: '3 possible fusion candidates found',
      body: 'Review your activities for duplicate multi-device recordings.',
    })

    for (const [lang, expectedSingle, expectedMultiple] of [
      ['es', '1 posible candidato de fusión encontrado', '3 posibles candidatos de fusión encontrados'],
      ['fr', '1 candidat de fusion potentiel trouvé', '3 candidats de fusion potentiels trouvés'],
      ['it', '1 possibile candidato di fusione trovato', '3 possibili candidati di fusione trovati'],
    ] as const) {
      await i18n.changeLanguage(lang)
      expect(localizeNotification(single).title, `${lang} singular`).toBe(expectedSingle)
      expect(localizeNotification(multiple).title, `${lang} plural`).toBe(expectedMultiple)
    }
  })

  it('names the change of a planned geodata area change with its features', async () => {
    const item: NotificationItem = {
      id: 'n9',
      category: 'geodata',
      title: 'Planned change applied',
      read: false,
      created_at: '2026-12-09T00:00:00Z',
      data: {
        key: 'notifications.geodata.plannedChangeApplied',
        params: {
          label: 'Region B',
          area_id: 'area-b',
          kind: 'bbox',
          region_id: null,
          add_features: ['elevation'],
          remove_features: ['routing_brouter'],
          auto_update: false,
          delete: false,
          run_requested: true,
        },
      },
    }
    expect(localizeNotification(item)).toEqual({
      title: 'Geplante Änderung ausgeführt: Region B',
      body: 'Änderung: Höhendaten hinzufügen, Routenplanung (BRouter) entfernen und automatische Updates ausschalten. Sie wird im Hintergrund angewendet.',
    })
    await i18n.changeLanguage('en')
    expect(localizeNotification(item)).toEqual({
      title: 'Planned change made: Region B',
      body: 'Change: add Elevation data, remove Route planning (BRouter), and turn automatic updates off. It is applied in the background.',
    })
  })

  it('names a refused planned change with its area and reason', () => {
    const item: NotificationItem = {
      id: 'n10',
      category: 'geodata',
      title: 'Planned change not possible',
      read: false,
      created_at: '2026-12-09T00:00:00Z',
      data: {
        key: 'notifications.geodata.plannedChangeFailed',
        params: {
          label: 'Europe',
          area_id: 'area-eu',
          kind: 'catalog',
          region_id: 'europe',
          reason: 'feature_not_offered',
          feature: 'routing_badrouter',
          requires: null,
          add_features: ['routing_badrouter'],
          remove_features: [],
          auto_update: null,
          delete: false,
        },
      },
    }
    expect(localizeNotification(item)).toEqual({
      title: 'Geplante Änderung nicht möglich: Europa',
      body: 'Dieser Server bietet „Routenplanung mit Vorschlägen (BadRouter)“ nicht an. Geplant war: Routenplanung mit Vorschlägen (BadRouter) hinzufügen.',
    })
  })
  it('renders the notifications about area requests with their region, area and note', () => {
    const declined: NotificationItem = {
      id: 'n-request-declined',
      category: 'geodata',
      title: 'Gebietsanfrage abgelehnt',
      read: false,
      created_at: '2026-12-09T00:00:00Z',
      data: {
        key: 'notifications.geodata.requestDeclined',
        params: {
          request_id: 'r1',
          kind: 'bbox',
          region_id: null,
          iso: [],
          label: '',
          features: ['osm_data'],
          note: 'Zu groß',
        },
      },
    }
    expect(localizeNotification(declined)).toEqual({
      title: 'Gebietsanfrage abgelehnt',
      body: 'Deine Anfrage „Ausschnitt“ wurde abgelehnt. Hinweis der Admins: Zu groß',
    })

    const approved: NotificationItem = {
      ...declined,
      id: 'n-request-approved',
      title: 'Gebietsanfrage angenommen: Mein Gebiet',
      data: {
        key: 'notifications.geodata.requestApproved',
        params: {
          request_id: 'r1',
          kind: 'bbox',
          region_id: null,
          iso: [],
          label: '',
          features: ['osm_data'],
          note: '',
          area: {
            label: 'Mein Gebiet',
            kind: 'bbox',
            region_id: null,
            iso: [],
            label_default: true,
          },
        },
      },
    }
    expect(localizeNotification(approved).title).toBe('Gebietsanfrage angenommen: Mein Gebiet')
  })
})
