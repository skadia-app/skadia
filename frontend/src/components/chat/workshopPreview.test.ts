import { expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { fmtDateTimeSeconds } from '@/lib/format'
import { formatWorkshopPreview } from './workshopPreview'

it('shows the removal, its destination and the usage cut-off in workshop time', () => {
  const at = '2026-03-08T23:10:30Z'
  const since = '2025-01-03T08:02:21Z'
  const zone = 'Europe/Paris'
  const preview = {
    zone,
    changes: [{ name: 'A', kind: 'status', before: 'mounted', after: 'retired', at }],
    removals: [
      {
        part: 'A',
        gear: 'Bike',
        position: 'Chain',
        since,
        until: at,
        distanceM: 32000,
        activities: 4,
        movingTimeS: 3600,
      },
    ],
  }
  for (const locale of ['de', 'en', 'fr', 'es', 'it']) {
    const t = i18n.getFixedT(locale)
    const result = formatWorkshopPreview(preview, t, meters => String(meters), locale)
    expect(result).toContain(t('gearPages.status.retired'))
    expect(result).toContain('Bike · Chain')
    expect(result).toContain('32000')
    expect(result).toContain(fmtDateTimeSeconds(at, zone, locale))
    expect(result).toContain(fmtDateTimeSeconds(since, zone, locale))
  }
})

it('names related items and renders equipment fields and sports as text', () => {
  const at = '2026-03-08T23:10:30Z'
  const preview = {
    zone: 'UTC',
    changes: [
      {
        kind: 'edit',
        name: 'Bike',
        at,
        after: {
          attributes: { finish: 'Silver' },
          applicableSportPredicates: [{ sport_type: 'cycling', modifiers: { is_electric: true } }],
        },
      },
      { kind: 'rotation', at, related: [{ name: 'First' }, { name: 'Second' }] },
      { kind: 'service', at, related: [{ name: 'Check tension' }] },
    ],
    installations: [{ part: 'New', gear: 'Bike', since: at, other: [{ name: 'Existing' }] }],
    removals: [{ part: 'Tyre', gear: 'Bike', since: at, until: at, carried: true }],
  }
  for (const locale of ['de', 'en', 'fr', 'it', 'es']) {
    const t = i18n.getFixedT(locale)
    const result = formatWorkshopPreview(preview, t, String, locale)
    for (const name of ['Silver', 'First', 'Second', 'Check tension', 'Existing', 'Tyre'])
      expect(result).toContain(name)
    expect(result).not.toMatch(/chatPage|sport_type|is_electric|[{}"]/)
    expect(result).toContain(t('gearPages.form.yes'))
  }
})
