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

  it.each([
    ['de', 'Laufen'],
    ['en', 'Running'],
    ['fr', 'Course à pied'],
    ['it', 'Corsa'],
    ['es', 'Carrera'],
  ])('localizes a titleless activity in %s', (language, sport) => {
    const translate = i18n.getFixedT(language)
    const locale = { language, exists: (key: string) => i18n.exists(key, { lng: language }) }
    const params = {
      activity: 'running 2026-03-01',
      activity_sport: 'running',
      activity_date: '2026-03-01',
      title: 'New',
      gear: 'City Bike',
      fields: 'title',
      tag: 'Weekend',
      action: 'add',
    }
    for (const tool of ['rename_activity', 'tag_activity', 'set_activity_gear', 'update_activity_metadata']) {
      const summary = renderWriteSummary(translate, locale, tool, params, 'legacy')
      expect(summary).not.toContain(params.activity)
      expect(summary).toContain(sport)
      expect(summary).toContain(
        new Intl.DateTimeFormat(language, { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC' }).format(
          new Date('2026-03-01'),
        ),
      )
    }
  })

  it('translates enum params', () => {
    expect(renderWriteSummary(t, ex, 'tag_activity', { activity: 'A', action: 'add', tag: 'T' }, 'x')).toBe(
      "Aktivität 'A': Tag 'T' hinzufügen",
    )
    expect(renderWriteSummary(t, ex, 'update_gear_component_status', { component: 'K', status: 'stored' }, 'x')).toBe(
      'Status der Komponente K auf eingelagert setzen',
    )
  })

  it.each([
    [
      'tag_activity',
      { count: 1, affected: 1, unchanged: 0, activity: 'Ride' },
      /^Aktivität 'Ride': Tag 'T' hinzufügen\. Hat/,
    ],
    [
      'bulk_tag_activities',
      { count: 2, affected: 1, unchanged: 1 },
      /2 ausgewählt, geplante Änderungen 1, 1 unverändert\. Hat/,
    ],
  ])('shows planned changes and the weather notice for %s', (tool, counts, text) => {
    const params = { action: 'add', tag: 'T', ...counts }
    const add = renderWriteSummary(t, ex, tool, params, 'x')
    expect(add).toMatch(text)
    expect(add).toMatch(/Wetterdienst.*vier Nachkommastellen.*UTC/)
    expect(renderWriteSummary(t, ex, tool, { ...params, action: 'remove' }, 'x')).not.toContain('Wetterdienst')
  })

  it('keeps unknown enum values raw', () => {
    expect(
      renderWriteSummary(t, ex, 'record_health_metric', { metric: 'spo2', value: '', date: '2026-05-12' }, 'x'),
    ).toBe('spo2 =  für 2026-05-12 erfassen')
  })

  it('names changed fields and triggers in the language of the user', () => {
    expect(renderWriteSummary(t, ex, 'update_automation_rule', { rule: 'R', fields: 'is_active, actions' }, 'x')).toBe(
      "Regel 'R' ändern: Aktiv, Aktionen",
    )
    expect(renderWriteSummary(t, ex, 'update_tag', { tag: 'T', fields: 'color, frame_size' }, 'x')).toBe(
      "Tag 'T' ändern: Farbe, frame_size",
    )
    expect(renderWriteSummary(t, ex, 'create_automation_rule', { rule: 'R', trigger: 'on_import' }, 'x')).not.toContain(
      'on_import',
    )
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

  it('shows current tag impact and all zone outcomes in every locale', () => {
    for (const lng of ['de', 'en', 'fr', 'it', 'es'] as const) {
      const tl = i18n.getFixedT(lng)
      const exists = { exists: (key: string) => i18n.exists(key, { lng }) }
      const deletion = renderWriteSummary(
        tl,
        exists,
        'delete_tag',
        { tag: 'A', direct_assignments: 13, zone: 'one', routes: 4, removals: 5, rules: 0 },
        'fallback',
      )
      for (const part of ['A', '13', tl('chatPage.confirm.summaryValues.zone.one'), '4', '5', '0']) {
        expect(deletion).toContain(part)
      }
      const summaries = new Set<string>()
      for (const zone_effect of ['none', 'transfer', 'keep', 'discard']) {
        const summary = renderWriteSummary(
          tl,
          exists,
          'merge_tags',
          {
            source: 'Old tag',
            target: 'New tag',
            assignments: 19,
            transferable_assignments: 6,
            already_present_assignments: 5,
            discarded_assignments: 8,
            routes: 3,
            rules: 2,
            zone_effect,
          },
          'fallback',
        )
        for (const part of ['Old tag', 'New tag', '19', '6', '5', '8', '3', '2']) expect(summary).toContain(part)
        expect(summary).not.toContain('{{')
        summaries.add(summary)
      }
      expect(summaries.size).toBe(4)
    }
  })

  it('includes affected automation rules on delete_tag when nonzero and omits when zero or absent', () => {
    const baseParams = { tag: 'Pendeln', assignments: 3, zone: 'one', routes: 1, removals: 2 }

    expect(renderWriteSummary(t, ex, 'delete_tag', baseParams, 'fallback')).toBe(
      "Tag 'Pendeln' löschen - betrifft 3 Aktivitätszuordnungen, eine Zone, 1 Routenverknüpfungen und 2 Einträge im Entfernungsverlauf",
    )
    expect(renderWriteSummary(t, ex, 'delete_tag', { ...baseParams, rules: 0 }, 'fallback')).toBe(
      "Tag 'Pendeln' löschen - betrifft 3 Aktivitätszuordnungen, eine Zone, 1 Routenverknüpfungen und 2 Einträge im Entfernungsverlauf",
    )
    expect(renderWriteSummary(t, ex, 'delete_tag', { ...baseParams, rules: 1 }, 'fallback')).toBe(
      "Tag 'Pendeln' löschen - betrifft 3 Aktivitätszuordnungen, eine Zone, 1 Routenverknüpfungen, 2 Einträge im Entfernungsverlauf und 1 Automatisierungsregel",
    )
    expect(renderWriteSummary(t, ex, 'delete_tag', { ...baseParams, rules: 4 }, 'fallback')).toBe(
      "Tag 'Pendeln' löschen - betrifft 3 Aktivitätszuordnungen, eine Zone, 1 Routenverknüpfungen, 2 Einträge im Entfernungsverlauf und 4 Automatisierungsregeln",
    )
  })

  it('renders merge_tags with rules and discarded_assignments across zero, singular, and plural in all locales', () => {
    expect(renderWriteSummary(t, ex, 'merge_tags', { source: 'Alt', target: 'Neu' }, 'fallback')).toBe(
      "Tag 'Alt' mit 'Neu' zusammenführen",
    )
    expect(
      renderWriteSummary(
        t,
        ex,
        'merge_tags',
        { source: 'Alt', target: 'Neu', rules: 0, discarded_assignments: 0 },
        'fallback',
      ),
    ).toBe("Tag 'Alt' mit 'Neu' zusammenführen (aktualisiert keine Automatisierungsregeln)")
    expect(
      renderWriteSummary(
        t,
        ex,
        'merge_tags',
        { source: 'Alt', target: 'Neu', rules: 1, discarded_assignments: 1 },
        'fallback',
      ),
    ).toBe(
      "Tag 'Alt' mit 'Neu' zusammenführen (aktualisiert 1 Automatisierungsregel, verwirft 1 nicht zulässige Aktivitätszuordnung)",
    )
    expect(
      renderWriteSummary(
        t,
        ex,
        'merge_tags',
        { source: 'Alt', target: 'Neu', rules: 2, discarded_assignments: 3 },
        'fallback',
      ),
    ).toBe(
      "Tag 'Alt' mit 'Neu' zusammenführen (aktualisiert 2 Automatisierungsregeln, verwirft 3 nicht zulässige Aktivitätszuordnungen)",
    )

    for (const lng of ['en', 'fr', 'it', 'es'] as const) {
      const tl = i18n.getFixedT(lng)
      const exl = { exists: (key: string) => i18n.exists(key, { lng }) }
      const zeroSummary = renderWriteSummary(
        tl,
        exl,
        'merge_tags',
        { source: 'A', target: 'B', rules: 0, discarded_assignments: 0 },
        'fallback',
      )
      const pluralSummary = renderWriteSummary(
        tl,
        exl,
        'merge_tags',
        { source: 'A', target: 'B', rules: 2, discarded_assignments: 3 },
        'fallback',
      )
      const deleteRulesSummary = renderWriteSummary(
        tl,
        exl,
        'delete_tag',
        { tag: 'A', assignments: 1, zone: 'none', routes: 0, removals: 0, rules: 2 },
        'fallback',
      )
      expect(zeroSummary).not.toContain('{{')
      expect(pluralSummary).toContain('2')
      expect(pluralSummary).toContain('3')
      expect(pluralSummary).not.toContain('{{')
      expect(deleteRulesSummary).toContain('2')
      expect(deleteRulesSummary).not.toContain('{{')
    }
  })
})

it('labels health overrides once and explains calendar changes in every locale', () => {
  for (const [lang, load] of Object.entries({
    en: 'training load',
    de: 'Trainingsbelastung',
    it: 'carico di allenamento',
    es: 'carga de entrenamiento',
    fr: 'charge d’entraînement',
  })) {
    const t = i18n.getFixedT(lang)
    expect(t('account.preferences.timezoneHint')).toContain(load)
    expect(i18n.exists('chatPage.confirm.tools.record_health_metric.override', { lng: lang, fallbackLng: false })).toBe(
      true,
    )
    for (const metric of ['hrv_rmssd', 'weight_kg', 'sleep_hours']) {
      const key = 'chatPage.confirm.summaryValues.metric.'
      expect(i18n.exists(key + metric + '_override', { lng: lang, fallbackLng: false })).toBe(true)
      expect(t(key + metric + '_override')).toBe(t(key + metric))
    }
  }
})
