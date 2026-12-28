import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopPreview, WorkshopRow } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { MountChanges, StaysMounted } from './WorkshopConfirmation'

const schema = {
  gearTypes: [{ key: 'synthetic.vehicle' }],
  componentTypes: [{ key: 'synthetic.tyre', labels: { de: 'Reifen', en: 'Tyre' } }],
  templates: [{ gearType: 'synthetic.vehicle', slots: [{ key: 'front', componentType: 'synthetic.tyre' }] }],
} as unknown as EffectiveGearSchema
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/lib/gearSchema', () => ({ useGearSchema: () => schema }))

const row = (kind: string, id: string, typeKey: string) =>
  ({ target: { kind, id }, name: id, typeKey }) as unknown as WorkshopRow

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

describe('MountChanges', () => {
  it('keeps the effective shifter side distinct from local slots with the same key', () => {
    const position = 'shift_lever_left'
    const bike = row('gear', 'Bike', 'bike.road')
    const bar = row('part', 'Bar', 'bike.handlebar')
    for (const [holder, labels] of [
      [bike, { de: 'Eigener Platz', en: 'Personal slot' }],
      [bar, { de: 'Griff', en: 'Grip' }],
    ] as const) {
      holder.definition = {
        target: holder.target,
        typeKey: holder.typeKey,
        template: {
          key: 'personal.' + holder.target.id,
          labels,
          slots: [{ key: position, componentType: 'bike.shift_lever', labels }],
        },
      }
    }
    const mount = { partId: 'Lever', start: '2026-03-01T10:00:00Z' }
    const preview: WorkshopPreview = {
      revision: '1',
      digest: 'digest',
      operations: [],
      impact: null,
      issues: null,
      mountImpact: {
        before: { direct: [], effective: [] },
        after: {
          direct: [{ ...mount, parentId: 'Bar', slot: position, bikePosition: position }],
          effective: [{ ...mount, gearId: 'Bike', position }],
        },
      },
    }
    render(<MountChanges preview={preview} zone="UTC" name={target => target.id} rows={[bike, bar]} />)
    const [attachment, effective] = screen.getAllByRole('listitem')
    expect(attachment).toHaveTextContent('Lever → Bar · Grip · Left shifter')
    expect(effective).toHaveTextContent('Lever → Bike · Left shifter')
    expect(effective).not.toHaveTextContent('Personal slot')
  })

  it.each(['precision', 'pair'])('counts the whole mounting once and dates the side separately for %s', reason => {
    const lever = row('part', 'Lever', 'bike.shift_lever')
    const direct = { partId: 'Lever', gearId: 'Bike', start: '2026-01-01T10:00:00Z' }
    const use = { ...direct, activities: 3, distanceM: 1900000 }
    const at = '2026-03-01T10:00:00Z'
    const position = 'shift_lever_left'
    const preview: WorkshopPreview = {
      revision: '1',
      digest: 'digest',
      operations: [],
      impact: null,
      issues: null,
      mountImpact: {
        before: { direct: [direct], effective: [use] },
        after: {
          direct: [
            { ...direct, end: at },
            { ...direct, start: at, bikePosition: position, positionReason: reason },
          ],
          effective: [{ ...use, position, positionFrom: at }],
        },
      },
    }
    render(<MountChanges preview={preview} zone="UTC" name={target => target.id} rows={[lever]} />)
    const [before, earlier, clarified, mounting] = screen.getAllByRole('listitem')
    expect(before).toHaveTextContent('3 activities')
    expect(earlier).toHaveTextContent(/Side unknown.*Jan 1, 2026.*Mar 1, 2026/)
    expect(clarified).toHaveTextContent(/Left shifter.*Mar 1, 2026/)
    expect(clarified).not.toHaveTextContent(/Jan 1|activities/)
    expect(mounting).toHaveTextContent('Left shifter since Mar 1, 2026')
    expect(mounting).toHaveTextContent(/Jan 1, 2026.*3 activities/)
    expect(screen.getAllByText(/3 activities/)).toHaveLength(2)
  })

  it('distinguishes a dated side clarification on the same stored assembly in the before and after comparison', () => {
    const bar = row('part', 'Spare handlebar', 'bike.handlebar')
    bar.definition = {
      target: bar.target,
      typeKey: bar.typeKey,
      template: {
        key: 'personal.controls',
        labels: { de: 'Bedienung' },
        slots: [{ key: 'shared_place', componentType: 'bike.shift_lever', labels: { de: 'Griff', en: 'Grip' } }],
      },
    }
    const lever = row('part', 'Lever', 'bike.shift_lever')
    const direct = {
      partId: lever.target.id,
      parentId: bar.target.id,
      slot: 'shared_place',
      start: '2026-03-01T10:00:00Z',
    }
    const at = '2026-04-01T10:00:00Z'
    const preview: WorkshopPreview = {
      revision: '1',
      digest: 'digest',
      operations: [],
      impact: null,
      issues: null,
      mountImpact: {
        before: { direct: [direct], effective: [] },
        after: {
          direct: [
            { ...direct, end: at },
            { ...direct, start: at, bikePosition: 'shift_lever_right', positionReason: 'precision' },
          ],
          effective: [],
        },
      },
    }
    render(<MountChanges preview={preview} zone="UTC" name={target => target.id} rows={[bar, lever]} />)
    const [before, earlier, clarified] = screen.getAllByRole('listitem')
    for (const item of [before, earlier]) {
      expect(item).toHaveTextContent('Lever → Spare handlebar · Grip · Side unknown')
    }
    expect(clarified).toHaveTextContent('Lever → Spare handlebar · Grip · Right shifter')
    expect(clarified).toHaveTextContent('Apr 1, 2026')
  })

  it('names the slot of a mounting with its position label instead of the raw key', () => {
    const mount = { partId: 'tyre', gearId: 'vehicle', start: '2026-04-01T07:30:00Z' }
    const preview = {
      revision: '1',
      digest: 'digest',
      operations: null,
      impact: null,
      issues: null,
      mountImpact: {
        before: { direct: null, effective: null },
        after: {
          direct: [
            { ...mount, slot: 'front' },
            { ...mount, partId: 'spare', slot: 'unknown_slot' },
          ],
          effective: null,
        },
      },
    } as WorkshopPreview
    render(
      <MountChanges
        preview={preview}
        zone="Europe/Berlin"
        name={target => target.id}
        rows={[row('gear', 'vehicle', 'synthetic.vehicle'), row('part', 'tyre', 'synthetic.tyre')]}
      />,
    )
    const items = screen.getAllByRole('listitem').map(item => item.textContent ?? '')
    // The position follows the destination with a separator, never glued to its name.
    expect(items[0]).toMatch(/^tyre → vehicle · Tyre/)
    expect(items[1]).toMatch(/^spare → vehicle · Unknown position/)
    expect(screen.queryByText(/front/)).toBeNull()
  })

  it('says that equipment or a part is unknown instead of showing its id', () => {
    const direct = { partId: '5a1f33c7-0000', gearId: '9be04d12-0000', start: '2026-04-01T07:30:00Z' }
    const preview = {
      revision: '1',
      digest: 'digest',
      operations: null,
      impact: null,
      issues: null,
      mountImpact: { before: { direct: null, effective: null }, after: { direct: [direct], effective: null } },
    } as WorkshopPreview
    render(<MountChanges preview={preview} zone="UTC" name={() => undefined} rows={[]} />)
    expect(screen.getByRole('listitem')).toHaveTextContent(/^Unknown part → Unknown equipment/)
  })

  it('dates the transferred attachment from the new bar even when the bike mounting continues', () => {
    const start = '2026-01-01T10:00:00Z'
    const at = '2026-03-01T10:00:00Z'
    const position = 'shift_lever_left'
    const preview: WorkshopPreview = {
      revision: '1',
      digest: 'digest',
      operations: [],
      impact: null,
      issues: null,
      mountImpact: {
        before: { direct: [], effective: [] },
        after: {
          direct: [{ partId: 'Lever', parentId: 'Bar', start: at, bikePosition: position, positionReason: 'transfer' }],
          effective: [{ partId: 'Lever', gearId: 'Bike', start, position, positionFrom: at }],
        },
      },
    }
    render(<MountChanges preview={preview} zone="UTC" name={target => target.id} rows={[]} />)
    const [bar, bike] = screen.getAllByRole('listitem')
    expect(bar).toHaveTextContent(/Lever → Bar.*Mar 1, 2026/)
    expect(bar).not.toHaveTextContent('Jan 1, 2026')
    expect(bike).toHaveTextContent(/Lever → Bike.*Jan 1, 2026/)
  })

  it('dates an attachment documented only from the takeover from the mounting it continues', () => {
    const takeover = '2026-12-19T21:33:00Z'
    const installed = '2025-12-04T09:15:00Z'
    const direct = { partId: 'tyre', parentId: 'wheel', slot: 'front', start: takeover }
    const preview = (effective: NonNullable<WorkshopPreview['mountImpact']>['before']['effective']) =>
      ({
        revision: '1',
        digest: 'digest',
        operations: null,
        impact: null,
        issues: null,
        mountImpact: { before: { direct: [direct], effective }, after: { direct: null, effective: null } },
      }) as WorkshopPreview
    const view = (p: WorkshopPreview) =>
      render(
        <MountChanges
          preview={p}
          zone="UTC"
          name={target => target.id}
          rows={[row('gear', 'vehicle', 'synthetic.vehicle'), row('part', 'tyre', 'synthetic.tyre')]}
        />,
      )
    const { unmount } = view(
      preview([{ partId: 'tyre', gearId: 'vehicle', position: 'front', start: installed, positionFrom: takeover }]),
    )
    const [attachment, mounting] = screen.getAllByRole('listitem').map(item => item.textContent ?? '')
    expect(attachment).toMatch(/^tyre → wheel · Tyre/)
    expect(attachment).toContain('Dec 4, 2025')
    expect(attachment).toContain('Location verified from Dec 19, 2026')
    expect(mounting).toMatch(/^tyre → vehicle/)
    expect(mounting).toContain('Dec 4, 2025')
    unmount()
    // A mounting that starts with the attachment keeps the attachment's own start.
    view(preview([{ partId: 'tyre', gearId: 'vehicle', position: 'front', start: takeover }]))
    const [own] = screen.getAllByRole('listitem').map(item => item.textContent ?? '')
    expect(own).toMatch(/^tyre → wheel · TyreDec 19, 2026/)
    expect(own).not.toContain('Location verified')
  })

  it('shows what each mounting counts before and after, and where the change can be cancelled', () => {
    const direct = { partId: 'tyre', gearId: 'vehicle', slot: 'front', start: '2026-04-01T00:00:00Z' }
    const use = { partId: 'tyre', gearId: 'vehicle', position: 'front', movingTimeS: 0 }
    const preview = {
      revision: '1',
      digest: 'digest',
      operations: [],
      impact: null,
      issues: null,
      mountImpact: {
        before: { direct: [direct], effective: [{ ...use, start: direct.start, activities: 1, distanceM: 20000 }] },
        after: {
          direct: [{ ...direct, start: '2026-03-01T00:00:00Z' }],
          effective: [{ ...use, start: '2026-03-01T00:00:00Z', activities: 3, distanceM: 60000 }],
        },
      },
    } as unknown as WorkshopPreview
    render(
      <MountChanges
        preview={preview}
        zone="UTC"
        name={target => target.id}
        rows={[row('gear', 'vehicle', 'synthetic.vehicle')]}
      />,
    )
    const [before, after] = screen.getAllByRole('listitem').map(item => item.textContent ?? '')
    expect(before).toContain('1 activity · 20')
    expect(after).toContain('3 activities · 60')
    expect(screen.getByText('You can cancel the change later in the history.')).toBeTruthy()
  })

  it('marks what the activities prove for a mounting only at least', () => {
    const reading = (value: number, minimum: number, certainty: string) => ({ value, minimum, certainty })
    const preview = {
      operations: [],
      mountImpact: {
        before: { direct: [], effective: [] },
        after: {
          direct: [],
          effective: [
            {
              partId: 'tyre',
              gearId: 'vehicle',
              start: '2026-04-01T00:00:00Z',
              activities: 3,
              distanceM: 60000,
              movingTimeS: 7200,
              totals: {
                activity_count: reading(3, 3, 'minimum'),
                distance_m: reading(60000, 60000, 'minimum'),
                moving_time_s: reading(7200, 3600, 'estimate'),
              },
            },
          ],
        },
      },
    } as unknown as WorkshopPreview
    render(<MountChanges preview={preview} zone="UTC" name={target => target.id} rows={[]} />)
    const text = screen.getByRole('listitem').textContent
    expect(text).toContain('≥ 3 activities · ≥ 60')
    expect(text).toMatch(/≈ 2/)
  })
})

it('says how many parts stay on equipment that is retired', () => {
  const on = (id: string, parentId?: string) => ({
    ...row('part', id, 'synthetic.tyre'),
    review: 'confirmed',
    at: { state: 'mounted', gearId: 'vehicle', parentId },
  })
  const rows = [on('wheel'), on('tyre', 'wheel'), on('saddle')] as unknown as WorkshopRow[]
  const retire = { id: 'retire', kind: 'status', target: { kind: 'gear', id: 'vehicle' }, data: { state: 'retired' } }
  const move = {
    id: 'move',
    kind: 'move',
    data: { moves: [{ partId: 'wheel' }] },
    target: { kind: 'part', id: 'wheel' },
  }
  const preview = (operations: object[]) => ({ operations }) as unknown as WorkshopPreview
  const { rerender } = render(<StaysMounted preview={preview([retire])} rows={rows} />)
  expect(screen.getByText('3 parts stay mounted.')).toBeInTheDocument()
  rerender(<StaysMounted preview={preview([move, retire])} rows={rows} />)
  expect(screen.getByText('1 part stays mounted.')).toBeInTheDocument()
})
