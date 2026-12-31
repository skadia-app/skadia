import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { recomputeLines, selectionLines } from './selectionPreview'

const km = (meters: number | null | undefined) => `${(meters ?? 0) / 1000} km`
const everyFilter = {
  activity_id_count: 60,
  all_history: true,
  country_codes: ['CH', 'IT'],
  date_from: '2026-03-01',
  date_to: '2026-03-31',
  days: 30,
  gear_id: '11111111-1111-4111-8111-111111111111',
  is_commute: false,
  is_electric: true,
  is_indoor: false,
  is_virtual: false,
  max_distance_km: 40,
  min_distance_km: 5,
  sport_type: 'cycling',
  sub_type: 'gravel_cycling',
  tag_name: 'Weekend',
  title_search: 'Lake',
}

describe('selectionLines', () => {
  it('names days, countries and the sport in words', () => {
    const lines = selectionLines(everyFilter, i18n.getFixedT('de'), km, 'de')
    expect(lines).toEqual([
      'Einzeln ausgewählte Aktivitäten: 60',
      'Gesamter Verlauf: Ja',
      'Länder: Schweiz, Italien',
      'Von: 1. März 2026',
      'Bis: 31. März 2026',
      'Letzte Tage: 30',
      'Gear-ID: 11111111-1111-4111-8111-111111111111',
      'Pendeln: Nein',
      'E-Bike: Ja',
      'Indoor: Nein',
      'Virtuell: Nein',
      'Distanz höchstens: 40 km',
      'Distanz mindestens: 5 km',
      'Sportart: Radfahren (Gravel)',
      'Tag: Weekend',
      'Titel enthält: Lake',
    ])
  })

  it.each(['de', 'en', 'fr', 'it', 'es'])('shows no field name of the server in %s', language => {
    const t = i18n.getFixedT(language)
    const lines = [
      ...selectionLines({ ...everyFilter, sport_query: 'gravel' }, t, km, language),
      ...selectionLines({ sub_type: 'mountain' }, t, km, language),
      ...recomputeLines({ scope: ['gear_usage', 'lift_stats'], gear_usage_may_change: true }, t),
    ].join('\n')
    expect(lines).not.toMatch(/[a-z]_[a-z]|chatPage|common\.|cycling|\bCH\b|2026-03/)
    expect(lines.split('\n')).toHaveLength(20)
  })

  it('shows a subtype that the sport does not name, and none as well', () => {
    const lines = (criteria: Record<string, unknown>) => selectionLines(criteria, i18n.getFixedT('de'), km, 'de')
    expect(lines({ sport_type: 'cycling', sub_type: '' })).toEqual(['Sportart: Radfahren', 'Unterart: Ohne Angabe'])
    expect(lines({ sub_type: '' })).toEqual(['Unterart: Ohne Angabe'])
    expect(lines({ sport_type: 'cycling', sub_type: 'later' })).toEqual(['Sportart: Radfahren', 'Unterart: later'])
  })

  it('names the gear', () => {
    expect(selectionLines({ gear_name: 'City Bike' }, i18n.getFixedT('es'), km, 'es')).toEqual([
      'Equipamiento: City Bike',
    ])
  })

  it('keeps unknown country codes without losing other localized names', () => {
    expect(selectionLines({ country_codes: ['?', 'CH', '', 'IT'] }, i18n.getFixedT('en'), km, 'en')).toEqual([
      'Countries: ?, Switzerland, , Italy',
    ])
  })

  it('keeps a filter it does not know', () => {
    expect(selectionLines({ later: 'x', country_codes: ['?'] }, i18n.getFixedT('en'), km, 'en')).toEqual([
      'later: x',
      'Countries: ?',
    ])
  })
})

describe('recomputeLines', () => {
  it.each([
    ['de', 'Neuberechnung: Gear-Nutzung'],
    ['en', 'Recalculation: Gear usage'],
    ['es', 'Recálculo: Uso del equipamiento'],
    ['fr', 'Recalcul: Utilisation de l’équipement'],
    ['it', 'Ricalcolo: Uso del Gear'],
  ])('describes the pending recalculation neutrally in %s', (language, line) => {
    expect(recomputeLines({ scope: ['gear_usage'] }, i18n.getFixedT(language))).toEqual([line])
  })
})
