import { beforeEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { resources } from '@/i18n/resources'
import { AREA_REQUEST_NOTIFICATIONS, areaRequestNotification } from './areaRequestNotifications'

const BBOX_PARAMS = {
  request_id: 'r1',
  kind: 'bbox',
  region_id: null,
  iso: [],
  label: '',
  features: ['osm_data', 'elevation'],
}

const CATALOG_PARAMS = {
  request_id: 'r2',
  kind: 'catalog',
  region_id: 'luxembourg',
  iso: ['LU'],
  label: 'Luxemburg',
  features: ['osm_data'],
}

const AREA = {
  label: 'Mein Gebiet',
  kind: 'bbox',
  region_id: null,
  iso: [],
  label_default: true,
}

describe('areaRequestNotification', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('ignores other keys', () => {
    expect(areaRequestNotification('notifications.geodata.plannedChangeApplied', {})).toBeNull()
    expect(areaRequestNotification('notifications.jobs.completed', {})).toBeNull()
  })

  it('tells the admins about a new request without rectangle or note', () => {
    const n = areaRequestNotification(AREA_REQUEST_NOTIFICATIONS.created, BBOX_PARAMS)
    expect(n).toEqual({
      title: 'Neue Gebietsanfrage',
      body: 'Angefragt: „Ausschnitt“ mit Kartendaten und Höhendaten. Du findest die Anfrage unter Admin › Geodaten.',
    })
  })

  it('names a catalogue region in the UI language', async () => {
    const n = areaRequestNotification(AREA_REQUEST_NOTIFICATIONS.created, CATALOG_PARAMS)
    expect(n?.body).toContain('„Luxemburg“')
    await i18n.changeLanguage('fr')
    expect(areaRequestNotification(AREA_REQUEST_NOTIFICATIONS.created, CATALOG_PARAMS)?.body).toContain(
      '« Luxembourg »',
    )
  })

  it('tells the requester about a decline, with the note of the admins when there is one', () => {
    expect(areaRequestNotification(AREA_REQUEST_NOTIFICATIONS.declined, { ...BBOX_PARAMS, note: '' })).toEqual({
      title: 'Gebietsanfrage abgelehnt',
      body: 'Deine Anfrage „Ausschnitt“ wurde abgelehnt.',
    })
    expect(
      areaRequestNotification(AREA_REQUEST_NOTIFICATIONS.declined, { ...BBOX_PARAMS, note: 'Zu groß' })?.body,
    ).toBe('Deine Anfrage „Ausschnitt“ wurde abgelehnt. Hinweis der Admins: Zu groß')
  })

  it('names the area an approval created, as the admin labelled it', () => {
    const n = areaRequestNotification(AREA_REQUEST_NOTIFICATIONS.approved, { ...BBOX_PARAMS, note: '', area: AREA })
    expect(n?.title).toBe('Gebietsanfrage angenommen: Mein Gebiet')
    expect(n?.body).toBe(
      'Die Admins richten das Gebiet ein. Du bekommst eine Benachrichtigung, sobald die Daten bereit sind.',
    )
    const withNote = areaRequestNotification(AREA_REQUEST_NOTIFICATIONS.approved, {
      ...BBOX_PARAMS,
      note: 'Viel Spaß',
      area: AREA,
    })
    expect(withNote?.body).toMatch(/Hinweis der Admins: Viel Spaß$/)
  })

  it('names a linked catalogue area in the UI language', () => {
    const n = areaRequestNotification(AREA_REQUEST_NOTIFICATIONS.approved, {
      ...CATALOG_PARAMS,
      note: '',
      area: { label: 'Luxemburg', kind: 'catalog', region_id: 'luxembourg', iso: ['LU'] },
    })
    expect(n?.title).toBe('Gebietsanfrage angenommen: Luxemburg')
  })

  it('falls back to the requested region when the approval names no area', () => {
    const n = areaRequestNotification(AREA_REQUEST_NOTIFICATIONS.approved, { ...CATALOG_PARAMS, note: '' })
    expect(n?.title).toBe('Gebietsanfrage angenommen: Luxemburg')
  })

  it('tells the requester that the area is ready, or that setting it up failed', () => {
    const ready = areaRequestNotification(AREA_REQUEST_NOTIFICATIONS.areaReady, {
      ...BBOX_PARAMS,
      note: '',
      area: AREA,
      outcome: 'ok',
    })
    expect(ready).toEqual({
      title: 'Angefragtes Gebiet bereit: Mein Gebiet',
      body: 'Die Daten für „Mein Gebiet“ sind eingerichtet und stehen jetzt zur Verfügung.',
    })
    const failed = areaRequestNotification(AREA_REQUEST_NOTIFICATIONS.areaReady, {
      ...BBOX_PARAMS,
      note: '',
      area: AREA,
      outcome: 'failed',
    })
    expect(failed?.title).toBe('Angefragtes Gebiet nicht eingerichtet: Mein Gebiet')
    expect(failed?.body).toContain('Fehler')
  })

  it('tolerates missing params', () => {
    for (const key of Object.values(AREA_REQUEST_NOTIFICATIONS)) {
      const n = areaRequestNotification(key, {})
      expect(n?.title).toBeTruthy()
      expect(n?.body).toBeTruthy()
    }
  })
})

describe('area request notification texts', () => {
  type Tree = { [key: string]: string | Tree }
  const KEYS: Record<string, string[]> = {
    requestCreated: ['title', 'body'],
    requestDeclined: ['title', 'body', 'bodyNote'],
    requestApproved: ['title', 'body', 'bodyNote'],
    requestAreaReady: ['title', 'body', 'titleFailed', 'bodyFailed'],
  }

  it.each(['de', 'en', 'fr', 'it', 'es'] as const)('exist in the %s catalogue', lang => {
    const geodata = ((resources[lang] as unknown as Tree).notifications as Tree).geodata as Tree
    for (const [key, parts] of Object.entries(KEYS)) {
      for (const part of parts) {
        const text = (geodata[key] as Tree | undefined)?.[part]
        expect(typeof text, `${lang}: ${key}.${part}`).toBe('string')
        expect((text as string).length).toBeGreaterThan(0)
      }
    }
  })
})
