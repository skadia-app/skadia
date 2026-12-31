import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { fmtTime } from '@/lib/format'
import { formatPlannedRoutePreview } from './plannedRoutePreview'

const preview = {
  kind: 'planned_route',
  route_label: 'K47',
  name: 'Synthetic Round',
  description: 'Slow\nDistanz: 5 km',
  sport_type: 'cycling',
  is_electric: true,
  is_commute: false,
  profile: 'Trekking',
  total_distance_m: 12345,
  preview_expires_at: '2026-05-01T08:30:00Z',
  points: [
    { name: 'Synthetic Depot', lat: 48.1, lng: 11.1 },
    { lat: 48.15, lng: 11.15 },
    { name: 'Synthetic Pass', lat: 48.2, lng: 11.2 },
  ],
}

describe('formatPlannedRoutePreview', () => {
  const text = (value: Record<string, unknown>) =>
    formatPlannedRoutePreview(value, i18n.getFixedT('de'), m => `${m} m`, 'de')

  it('tells which route is saved, as what and until when', () => {
    const lines = text(preview).split('\n')
    expect(lines).toEqual([
      'Kurzbezeichnung: K47',
      'Name: Synthetic Round',
      'Beschreibung: Slow',
      '  Distanz: 5 km',
      expect.stringMatching(/^Sportart: Radfahren · E-/),
      'Distanz: 12345 m',
      'Profil: Trekking',
      'Wegpunkte (3):',
      '  1. Synthetic Depot',
      '  2. 48.1500, 11.1500',
      '  3. Synthetic Pass',
      `Vorschau gültig bis: ${fmtTime('2026-05-01T08:30:00Z', undefined, 'de')}`,
    ])
  })

  it('leaves out what the preview does not say', () => {
    expect(text({ kind: 'planned_route', name: 'Synthetic Round', description: null })).toBe('Name: Synthetic Round')
  })
})
