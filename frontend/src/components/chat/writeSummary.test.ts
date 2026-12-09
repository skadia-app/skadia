import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { renderWriteSummary } from './writeSummary'

describe('renderWriteSummary', () => {
  const t = i18n.getFixedT('de')
  const ex = { exists: (key: string) => i18n.exists(key, { lng: 'de' }) }

  it('interpolates params and keeps user names raw', () => {
    expect(renderWriteSummary(t, ex, 'rename_activity', { activity: 'Alt & <b>', title: 'Neu' }, 'x')).toBe(
      "Aktivität 'Alt & <b>' in 'Neu' umbenennen",
    )
  })

  it('translates enum params', () => {
    expect(renderWriteSummary(t, ex, 'tag_activity', { activity: 'A', action: 'add', tag: 'T' }, 'x')).toBe(
      "Aktivität 'A': Tag 'T' hinzufügen",
    )
    expect(renderWriteSummary(t, ex, 'update_gear_component_status', { component: 'K', status: 'stored' }, 'x')).toBe(
      'Status der Komponente K auf eingelagert setzen',
    )
  })

  it('keeps unknown enum values raw', () => {
    expect(
      renderWriteSummary(t, ex, 'record_health_metric', { metric: 'spo2', value: '', date: '2026-05-12' }, 'x'),
    ).toBe('spo2 =  für 2026-05-12 erfassen')
  })

  it('uses plural forms for count', () => {
    expect(renderWriteSummary(t, ex, 'start_recompute_activities', { count: 1 }, 'x')).toBe('1 Aktivität neu berechnen')
    expect(renderWriteSummary(t, ex, 'start_recompute_activities', { count: 5 }, 'x')).toBe(
      '5 Aktivitäten neu berechnen',
    )
  })

  it('translates an empty service description', () => {
    expect(
      renderWriteSummary(
        t,
        ex,
        'record_gear_service_event',
        { description: '', component: 'K', date: '2026-05-13' },
        'x',
      ),
    ).toBe('Service-Eintrag für Komponente K am 2026-05-13 erfassen')
  })

  it('falls back without params or without a catalog entry', () => {
    expect(renderWriteSummary(t, ex, 'rename_activity', undefined, 'English text')).toBe('English text')
    expect(renderWriteSummary(t, ex, 'no_such_tool', { a: 'b' }, 'English text')).toBe('English text')
  })
})
