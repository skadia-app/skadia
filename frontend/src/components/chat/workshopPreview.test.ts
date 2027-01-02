import { expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { fmtDateTimeSeconds, fmtDuration } from '@/lib/format'
import type { UnitFormatters } from '@/lib/useUnitFormatters'
import { formatWorkshopPreview } from './workshopPreview'

const units = (locale: string) =>
  ({
    options: { locale, units: 'metric' },
    formatDistance: (meters: number) => `${meters / 1000} km`,
  }) as unknown as UnitFormatters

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
    const result = formatWorkshopPreview(preview, t, units(locale), locale)
    expect(result).toContain(t('gearPages.status.retired'))
    expect(result).toContain('Bike · Chain')
    expect(result).toContain('32 km')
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
    const result = formatWorkshopPreview(preview, t, units(locale), locale)
    for (const name of ['Silver', 'First', 'Second', 'Check tension', 'Existing', 'Tyre'])
      expect(result).toContain(name)
    expect(result).not.toMatch(/chatPage|sport_type|is_electric|[{}"]/)
    expect(result).toContain(t('gearPages.form.yes'))
  }
})

it('shows a swap with its destination, fill, intervals and effect on activities', () => {
  const at = '2026-03-08T23:10:30Z'
  const preview = {
    zone: 'UTC',
    changes: [
      { kind: 'move', at, name: 'New tyre' },
      { kind: 'service', at, name: 'Hidden task owner', related: [{ name: 'Rotate' }], after: { conditions: [] } },
      { kind: 'status', at, name: 'Old chain', before: 'mounted', after: 'retired', target: { id: 'chain' } },
    ],
    removals: [
      { partId: 'tyre', part: 'Old tyre', gear: 'Bike', since: at, until: at, state: 'stored' },
      { partId: 'chain', part: 'Old chain', gear: 'Bike', since: at, until: at, state: 'retired' },
    ],
    installations: [
      {
        part: 'New tyre',
        parent: 'Wheel',
        since: at,
        intervals: [{ key: 'rotate', name: 'Rotate', conditions: [{ metric: 'distance_m', limit: 2000000 }] }],
        fills: [{ kind: 'keepFill', name: 'Milk' }],
      },
      { part: 'Other tyre', parent: 'Wheel', since: at, fills: [{ kind: 'discardFill', name: 'Old milk' }] },
    ],
  }
  const key = 'chatPage.confirm.preview.workshop'
  for (const locale of ['de', 'en', 'fr', 'it', 'es']) {
    const t = i18n.getFixedT(locale)
    const lines = formatWorkshopPreview(preview, t, units(locale), locale).split('\n')
    for (const line of [
      t(`${key}.outcome`, { part: 'Old tyre', state: t('gearPages.status.stored') }),
      t(`${key}.keepFill`, { name: 'Milk' }),
      t(`${key}.discardFill`, { name: 'Old milk' }),
    ])
      expect(lines).toContain(line)
    // The limits of an interval are part of what the user approves.
    expect(lines.filter(line => line.includes('Rotate') && /2[.,\s\u202f\u00a0]?000/.test(line))).toHaveLength(1)
    expect(lines.filter(line => line === t(`${key}.counts`))).toHaveLength(1)
    // The status change already says what becomes of the chain.
    expect(lines.filter(line => line.includes(t('gearPages.status.retired')))).toHaveLength(1)
    expect(lines.join('\n')).not.toMatch(/Hidden|chatPage|[{}]/)
  }
})

it('names positions, past and open uses, and what older records do not know', () => {
  const at = '2026-03-08T23:10:30Z'
  const until = '2026-04-08T10:00:00Z'
  const preview = {
    zone: 'UTC',
    removals: [
      {
        part: 'Old chain',
        gear: 'Bike',
        position: 'chain',
        since: at,
        until,
        sinceUnknown: true,
        atLeast: true,
        activities: 2,
        distanceM: 50000,
        movingTimeS: 3600,
      },
      {
        part: 'Axle',
        gear: 'Bike',
        since: at,
        until,
        estimated: true,
        activities: 3,
        distanceM: 32000,
        movingTimeS: 600,
      },
      { part: 'Link', gear: 'Bike', since: at, until, sinceUnknown: true, carried: true },
    ],
    installations: [
      { part: 'Lever', gear: 'Bike', position: 'my_clamp', positionLabels: { de: 'Meine Klemme' }, since: at },
    ],
    uses: [
      { part: 'Tyre', gear: 'Bike', position: 'tire_front', since: at },
      { part: 'Tyre', gear: 'Other bike', position: 'tire_front', since: at, until },
    ],
  }
  const key = 'chatPage.confirm.preview.workshop'
  for (const locale of ['de', 'en', 'fr', 'it', 'es']) {
    const t = i18n.getFixedT(locale)
    const date = (value: string) => fmtDateTimeSeconds(value, 'UTC', locale)
    const result = formatWorkshopPreview(preview, t, units(locale), locale)
    const lines = result.split('\n')
    expect(lines).toContain(t(`${key}.carriedUnknown`, { part: 'Link', place: 'Bike', until: date(until) }))
    expect(lines).toContain(t(`${key}.usageAtLeast`, { activities: '2', distance: '50 km', time: fmtDuration(3600) }))
    expect(lines).toContain(t(`${key}.usageEstimated`, { activities: '3', distance: '32 km', time: fmtDuration(600) }))
    expect(result).toContain('Bike · Meine Klemme')
    expect(lines.filter(line => line.startsWith('Tyre') && line.includes(date(at)))).toHaveLength(2)
    expect(lines.filter(line => line.startsWith('Tyre') && line.includes(date(until)))).toHaveLength(1)
    expect(lines.find(line => line.startsWith('Old chain'))).not.toContain(date(at))
    expect(result).not.toMatch(/chatPage|tire_front|my_clamp|Bike · chain|[{}]/)
  }
})
