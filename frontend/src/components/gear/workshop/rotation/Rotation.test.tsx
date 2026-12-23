import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { WorkshopOperation, RotationMemberView, RotationUsage, RotationView, WorkshopRow } from '@/api/workshop'
import { WorkshopMaintenance } from '../maintenance/Maintenance'
import { countNotices } from '@/test/noticeCounts'
import type { CareRow } from '../maintenance/types'
import { Rotation } from './Rotation'
import { RotationImpact } from './RotationImpact'
import type { RotationProps } from './types'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
  useCurrentUserId: () => 'owner',
}))
vi.mock('../useRecords', async () => {
  const { records } = await import('@/test/workshopDetailFixtures')
  return { useRecords: () => records({ operations: [], evidence: [] }) }
})
vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})

const initial = '2026-03-01T10:00:00Z'
const usedSlot = 'main-drive'
const otherSlot = 'auxiliary-drive'
const key = 'chain_elongation'
const location = { state: 'stored', active: false, free: true, reminders: false } as const
const usage = (meters: number): RotationUsage => ({
  value: meters,
  minimum: meters,
  complete: true,
  certainty: 'exact',
  historyGap: false,
  missingReadings: 0,
  conflict: false,
  estimated: false,
  provisional: false,
  source: 'activities',
})

function item(id: string, name: string, number: number): WorkshopRow {
  return {
    target: { kind: 'part', id },
    name,
    number,
    typeKey: 'bike.chain',
    review: 'none',
    today: location,
    at: location,
    totals: {},
    lifetime: {},
  }
}
const a = item('part-a', 'Touring chain', 12)
const b = item('part-b', 'Reserve chain', 24)
const incompatible = item('part-c', 'Eleven-speed chain', 36)
const newChain = item('part-d', 'Fresh chain', 48)
const gear: WorkshopRow = {
  ...a,
  target: { kind: 'gear', id: 'bicycle' },
  name: 'Training equipment',
  typeKey: 'bike',
  definition: {
    target: { kind: 'gear', id: 'bicycle' },
    typeKey: 'bike',
    template: {
      key: 'synthetic-drive-layout',
      labels: { de: 'Antrieb' },
      slots: [
        { key: usedSlot, labels: { en: 'Main drivetrain', de: 'Hauptantrieb' }, componentType: 'bike.chain' },
        { key: otherSlot, labels: { en: 'Auxiliary drivetrain', de: 'Hilfsantrieb' }, componentType: 'bike.chain' },
      ],
    },
  },
}
const active: RotationMemberView = {
  partId: a.target.id,
  number: a.number,
  state: 'mountedHere',
  availability: { ...location, state: 'mounted', gearId: gear.target.id, free: false },
  installUsage: { distance_m: usage(342_000) },
  installation: { gearId: gear.target.id, partId: a.target.id, start: initial, position: usedSlot },
  lifetime: { distance_m: usage(725_000) },
  measurementKey: key,
  measurement: {
    id: 'series-a',
    key,
    target: a.target,
    unit: '%',
    direction: 'increasing',
    limit: 0.5,
    latest: { id: 'measure-a', seriesId: 'series-a', at: initial, order: 0, value: 0 },
    warning: false,
  },
  progress: {
    metric: 'distance_m',
    limit: 500_000,
    minimum: 342_000,
    fraction: 0.684,
    complete: true,
    due: false,
    unclear: false,
    remaining: 158_000,
  },
  candidate: { selectable: false, reasons: ['alreadyMounted'] },
}
const reserve: RotationMemberView = {
  ...active,
  partId: b.target.id,
  state: 'stored',
  availability: location,
  number: b.number,
  measurement: undefined,
  lifetime: { distance_m: usage(440_000) },
  installUsage: { distance_m: usage(440_000) },
  installation: {
    gearId: gear.target.id,
    partId: b.target.id,
    start: initial,
    end: '2026-03-07T10:00:00Z',
    position: usedSlot,
  },
  progress: {
    metric: 'distance_m',
    limit: 500_000,
    minimum: 440_000,
    fraction: 0.88,
    complete: true,
    due: false,
    unclear: false,
  },
  candidate: { selectable: true },
}
const rejected: RotationMemberView = {
  ...reserve,
  partId: incompatible.target.id,
  number: incompatible.number,
  state: 'neverMounted',
  lifetime: { distance_m: usage(0) },
  installation: undefined,
  progress: undefined,
  installUsage: undefined,
  candidate: { selectable: false, reasons: ['incompatibleSpeed'] },
}
const group: RotationView = {
  id: 'rotation-a',
  gearId: gear.target.id,
  name: 'Training chains',
  position: usedSlot,
  memberIds: [a.target.id, b.target.id, incompatible.target.id],
  interval: { metric: 'distance_m', limit: 500_000 },
  order: [a.target.id, b.target.id, incompatible.target.id],
  rows: [reserve, active, rejected],
  activePartId: a.target.id,
  occupantPartId: a.target.id,
  nextPartId: b.target.id,
  partType: 'bike.chain',
  nextAction: 'replace',
  canEnrollOccupant: false,
  paused: false,
}

function setup(overrides: Partial<RotationProps> = {}) {
  const onReview = vi.fn()
  const onMeasure = vi.fn()
  const onNewPart = vi.fn()
  const props: RotationProps = {
    gear,
    inventory: [a, b, incompatible, newChain],
    rotations: [group],
    onReview,
    onMeasure,
    onNewPart,
    ...overrides,
  }
  return { props, onReview, onMeasure, onNewPart, ...render(<Rotation {...props} />) }
}

it('separates active and previous usage, shows a measured zero, and sorts only the reserve display', () => {
  const { onMeasure, onReview } = setup()
  expect(screen.getByText(/158[.,]0? km/)).toBeTruthy()
  expect(screen.getByText(/0\.00 %/)).toBeTruthy()
  expect(screen.queryByText(/limit reached|längungsgrenze erreicht/i)).toBeNull()
  const bars = screen.getAllByRole('progressbar')
  expect(bars[0]).toHaveAttribute('aria-valuenow', '68.4')
  expect(bars[1]).toHaveAttribute('aria-valuenow', '88')
  fireEvent.change(screen.getByRole('combobox', { name: /sort reserves|reserve nach/i }), {
    target: { value: 'distance_m' },
  })
  expect(screen.getAllByRole('listitem')[0]).toHaveTextContent(a.name)
  fireEvent.click(screen.getByRole('button', { name: new RegExp(`elongation.*${a.name}|längung.*${a.name}`, 'i') }))
  expect(onMeasure).toHaveBeenCalledWith(a.target, {
    key,
    unit: '%',
    direction: 'increasing',
    seriesId: 'series-a',
    limit: 0.5,
  })
  expect(onReview).not.toHaveBeenCalled()
})

it('reads a proven minimum aloud the way it is shown', () => {
  const partial = { ...active, progress: { ...active.progress!, complete: false } }
  setup({ rotations: [{ ...group, rows: [reserve, partial, rejected] }] })
  const [mounted, spare] = screen.getAllByRole('progressbar').map(bar => bar.getAttribute('aria-valuetext') ?? '')
  expect(mounted).toMatch(/^≥ /)
  expect(screen.getByText(mounted)).toBeInTheDocument()
  expect(spare).not.toContain('≥')
  expect(screen.getByText(spare)).toBeInTheDocument()
})

it('asks for confirmation before previewing a warned chain and keeps known incompatibilities unavailable', () => {
  const warned = {
    ...reserve,
    candidate: { selectable: true, confirmations: ['wearWarning', 'unresolvedCompatibility'] },
  }
  const { onReview } = setup({
    rotations: [
      { ...group, nextPartId: undefined, noSuggestionReason: 'noEligibleReserve', rows: [active, warned, rejected] },
    ],
  })
  expect(screen.queryByRole('button', { name: /swap to eleven|auf eleven/i })).toBeNull()
  expect(screen.getByText(/incompatible number|unpassende gangzahl/i)).toBeTruthy()
  // A reserve that needs confirming is still offered, so the note must not claim there is none.
  expect(screen.queryByText(/keine freie und geeignete reserve|no free, suitable reserve/i)).toBeNull()
  expect(screen.getByText(/something is still open on every reserve|bei jeder Reserve noch etwas offen/i)).toBeTruthy()
  const swap = screen.getByRole('button', { name: new RegExp(`swap to ${b.name}|auf ${b.name}`, 'i') })
  // The row action carries the same word as the swap everywhere else in the workshop.
  expect(swap).toHaveTextContent(/^(Swap|Wechseln)$/)
  fireEvent.click(swap)
  const dialog = within(screen.getByRole('dialog'))
  expect(dialog.getByText(/open wear warning|verschleißhinweis/i)).toBeTruthy()
  expect(onReview).not.toHaveBeenCalled()
  fireEvent.click(dialog.getByRole('button', { name: /änderungen prüfen/i }))
  expect(onReview).toHaveBeenCalledWith(
    [
      expect.objectContaining({
        kind: 'move',
        target: b.target,
        data: {
          moves: [{ partId: a.target.id }, { partId: b.target.id, gearId: gear.target.id, slot: usedSlot }],
        },
      }),
    ],
    expect.any(Function),
  )
})

it('names a position outside the equipment template instead of showing its key', () => {
  setup({ rotations: [{ ...group, position: 'chain' }] })
  expect(screen.queryByText('chain')).toBeNull()
  expect(screen.getAllByText(/^(Chain|Kette)$/).length).toBeGreaterThan(0)
})

it('edits an interval on the existing group without a mount and clears it independently', () => {
  const { onReview } = setup()
  fireEvent.click(screen.getByRole('button', { name: /every 500|alle 500/i }))
  let dialog = within(screen.getByRole('dialog'))
  fireEvent.change(dialog.getByRole('combobox', { name: /metric|kennzahl/i }), { target: { value: 'moving_time_s' } })
  const limit = dialog.getByRole('textbox')
  fireEvent.change(limit, { target: { value: '0' } })
  const save = dialog.getByRole('button', { name: /änderungen prüfen/i })
  expect(save).toBeDisabled()
  expect(save).toHaveAccessibleDescription(/greater than zero|größer als null/i)
  fireEvent.change(limit, { target: { value: '4.5' } })
  fireEvent.click(dialog.getByRole('button', { name: /änderungen prüfen/i }))
  expect(onReview).toHaveBeenLastCalledWith(
    [
      expect.objectContaining({
        kind: 'rotation',
        data: {
          rotation: {
            kind: 'set',
            group: expect.objectContaining({
              id: group.id,
              memberIds: group.memberIds,
              order: group.order,
              interval: { metric: 'moving_time_s', limit: 16_200 },
            }),
          },
        },
      }),
    ],
    expect.any(Function),
  )
  act(() => onReview.mock.lastCall?.[1]())
  expect(screen.queryByRole('dialog')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: /every 500|alle 500/i }))
  dialog = within(screen.getByRole('dialog'))
  fireEvent.click(dialog.getByRole('checkbox', { name: /set a change limit|wechselgrenze festlegen/i }))
  fireEvent.click(dialog.getByRole('button', { name: /änderungen prüfen/i }))
  expect(onReview).toHaveBeenLastCalledWith(
    [
      expect.objectContaining({
        kind: 'rotation',
        data: { rotation: { kind: 'set', group: expect.objectContaining({ interval: undefined }) } },
      }),
    ],
    expect.any(Function),
  )
})

it('creates a group at another catalog position with an explicit member order', () => {
  const { onReview } = setup()
  fireEvent.click(screen.getByRole('button', { name: /add rotation group|rotationsgruppe anlegen/i }))
  const dialog = within(screen.getByRole('dialog'))
  expect(dialog.getByRole('combobox', { name: /drive position|antriebsposition/i })).toHaveValue(otherSlot)
  fireEvent.click(dialog.getByRole('checkbox', { name: new RegExp(a.name) }))
  fireEvent.click(dialog.getByRole('checkbox', { name: new RegExp(b.name) }))
  fireEvent.click(dialog.getByRole('checkbox', { name: /explicit order|reihenfolge festlegen/i }))
  fireEvent.click(dialog.getByRole('button', { name: new RegExp(`move ${a.name}.*down|${a.name}.*nach unten`, 'i') }))
  fireEvent.click(dialog.getByRole('button', { name: /änderungen prüfen/i }))
  expect(onReview).toHaveBeenCalledWith(
    [
      expect.objectContaining({
        kind: 'rotation',
        target: gear.target,
        data: {
          rotation: {
            kind: 'create',
            group: expect.objectContaining({
              position: otherSlot,
              memberIds: [a.target.id, b.target.id],
              order: [b.target.id, a.target.id],
            }),
          },
        },
      }),
    ],
    expect.any(Function),
  )
})

function operation(kind: string, data: WorkshopOperation['data']): WorkshopOperation {
  return {
    kind,
    id: 'op',
    requestId: 'req',
    sequence: 3,
    at: initial,
    order: 1,
    version: 1,
    source: 'manual',
    target: gear.target,
    data,
  }
}

it('previews exact-limit effects without changing the evidenced installation', () => {
  render(
    <RotationImpact
      rotations={[group]}
      inventory={[a, b]}
      operations={[
        operation('rotation', {
          rotation: { kind: 'set', group: { ...group, interval: { metric: 'distance_m', limit: 342_000 } } },
        }),
      ]}
    />,
  )
  expect(screen.getByText(/change due|wechsel fällig/i)).toBeTruthy()
})

it('offers to enroll an eligible non-member installed by the proposed move', () => {
  const onEnroll = vi.fn()
  render(
    <RotationImpact
      rotations={[group]}
      inventory={[newChain]}
      onEnroll={onEnroll}
      operations={[
        operation('move', { moves: [{ partId: newChain.target.id, gearId: gear.target.id, slot: usedSlot }] }),
      ]}
    />,
  )
  // The choice explains what happens without it instead of hiding as a small link.
  expect(screen.getByText(/rotation pauses after this swap|pausiert die rotation nach diesem wechsel/i)).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: /add fresh chain|fresh chain in/i }))
  expect(onEnroll).toHaveBeenCalledWith(
    expect.objectContaining({
      kind: 'rotation',
      target: gear.target,
      data: {
        rotation: {
          kind: 'set',
          group: expect.objectContaining({
            memberIds: [...group.memberIds, newChain.target.id],
            order: [...(group.order ?? []), newChain.target.id],
          }),
        },
      },
    }),
  )
})

it('previews dissolution as an isolated group change and preselects the reserve part type and position', () => {
  const { onReview, onNewPart } = setup({ rotations: [{ ...group, legacy: true, createdAt: initial }] })
  fireEvent.click(screen.getByRole('button', { name: /add a part to stock|lagerteil anlegen/i }))
  expect(onNewPart).toHaveBeenCalledWith('bike.chain', {
    gearId: gear.target.id,
    position: usedSlot,
    rotationId: group.id,
  })
  const menu = screen.getByRole('button', { name: /actions for training chains|aktionen für training chains/i })
  fireEvent.pointerDown(menu, { button: 0, ctrlKey: false, pointerType: 'mouse' })
  fireEvent.click(screen.getByRole('menuitem', { name: /dissolve group|gruppe auflösen/i }))
  expect(onReview).toHaveBeenCalledWith([
    expect.objectContaining({
      kind: 'rotation',
      data: { rotation: { kind: 'dissolve', group: { id: group.id, legacy: true } } },
    }),
  ])
})

it('shows a paused group’s actual occupant and keeps historical rendering free of write actions', () => {
  const { onReview } = setup({
    readOnly: true,
    rotations: [
      {
        ...group,
        activePartId: undefined,
        occupantPartId: newChain.target.id,
        nextPartId: undefined,
        paused: true,
        canEnrollOccupant: true,
        rows: [reserve, rejected],
      },
    ],
  })
  expect(screen.getByText(/rotation paused|rotation pausiert/i)).toBeTruthy()
  expect(screen.getByText(/fresh chain/i)).toBeTruthy()
  expect(screen.queryByRole('button', { name: /montiertes teil aufnehmen|add mounted part/i })).toBeNull()
  expect(screen.queryByRole('button', { name: /längung erfassen|record elongation/i })).toBeNull()
  expect(onReview).not.toHaveBeenCalled()
})

it('offers a newly declared incoming part by its original batch reference', () => {
  const onEnroll = vi.fn()
  const target = { kind: 'part', id: 'preview-generated-part' }
  render(
    <RotationImpact
      rotations={[group]}
      references={{ 'new-reserve': target }}
      onEnroll={onEnroll}
      operations={[
        {
          ...operation('create', {
            identity: { name: 'New reserve', typeKey: 'bike.chain', definition: { target, typeKey: 'bike.chain' } },
          }),
          id: 'declare',
          target,
        },
        operation('move', { moves: [{ partId: target.id, gearId: gear.target.id, slot: usedSlot }] }),
      ]}
    />,
  )
  fireEvent.click(screen.getByRole('button', { name: /add new reserve|new reserve in/i }))
  expect(onEnroll).toHaveBeenCalledWith(
    expect.objectContaining({
      data: {
        rotation: { kind: 'set', group: expect.objectContaining({ memberIds: [...group.memberIds, 'new-reserve'] }) },
      },
    }),
  )
})

const memberRow = (name: string) =>
  screen.getAllByRole('listitem').find(item => item.textContent?.includes(name)) as HTMLElement

const progressOf = (metric: 'distance_m' | 'moving_time_s' | 'elevation_gain_m', limit: number, used: number) => ({
  metric,
  limit,
  minimum: used,
  fraction: used / limit,
  complete: true,
  due: used >= limit,
  unclear: false,
  remaining: used < limit ? limit - used : undefined,
  overrun: used > limit ? used - limit : undefined,
})
const withProgress = (progress: RotationMemberView['progress']): RotationView => ({
  ...group,
  rows: [reserve, { ...active, progress }, rejected],
})

it('states the remaining usage, the exact limit and an overrun of the mounted chain', () => {
  const { rerender } = render(
    <Rotation {...setupProps({ rotations: [withProgress(progressOf('distance_m', 500_000, 342_000))] })} />,
  )
  expect(screen.getByText(/158[.,]0? km/)).toBeTruthy()
  rerender(<Rotation {...setupProps({ rotations: [withProgress(progressOf('distance_m', 500_000, 500_000))] })} />)
  expect(screen.getByText(/wechsel fällig|change due/i)).toBeTruthy()
  rerender(<Rotation {...setupProps({ rotations: [withProgress(progressOf('distance_m', 500_000, 520_000))] })} />)
  expect(screen.getByText(/20[.,]0? km überfällig|20[.,]0? km overdue/i)).toBeTruthy()
})

it('shows the serial number apart from the name and states the next change in the summary strip', () => {
  setup()
  expect(screen.getAllByText(`#${a.number}`)[0]).toHaveClass('text-xs')
  expect(screen.getByText(/158[.,]0? km/).closest('div')).toHaveTextContent(`${a.name} → ${b.name}`)
})

it('measures the interval in moving time and ascent as well', () => {
  const time = { ...group, interval: { metric: 'moving_time_s' as const, limit: 36_000 } }
  const { rerender } = render(
    <Rotation
      {...setupProps({
        rotations: [
          { ...time, rows: [reserve, { ...active, progress: progressOf('moving_time_s', 36_000, 28_800) }, rejected] },
        ],
      })}
    />,
  )
  expect(screen.getByText(/nächster wechsel in 2 hr|next change in 2 hr/i)).toBeTruthy()
  const climb = { ...group, interval: { metric: 'elevation_gain_m' as const, limit: 10_000 } }
  rerender(
    <Rotation
      {...setupProps({
        rotations: [
          {
            ...climb,
            rows: [reserve, { ...active, progress: progressOf('elevation_gain_m', 10_000, 10_000) }, rejected],
          },
        ],
      })}
    />,
  )
  expect(screen.getByText(/wechsel fällig|change due/i)).toBeTruthy()
})

it('proposes the next chain for an empty slot and mounts it without removing anything', () => {
  const onReview = vi.fn()
  const empty: RotationView = {
    ...group,
    activePartId: undefined,
    occupantPartId: undefined,
    nextPartId: b.target.id,
    nextAction: 'mount',
    rows: [reserve, { ...active, state: 'stored', availability: location, candidate: { selectable: true } }, rejected],
  }
  render(<Rotation {...setupProps({ rotations: [empty], onReview })} />)
  expect(screen.getByText(/kein teil montiert|no part mounted/i)).toBeTruthy()
  fireEvent.click(screen.getAllByRole('button', { name: new RegExp(`${b.name}.*montieren|mount ${b.name}`, 'i') })[0])
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: /änderungen prüfen/i }))
  expect(onReview).toHaveBeenCalledWith(
    [
      expect.objectContaining({
        kind: 'move',
        target: b.target,
        data: { moves: [{ partId: b.target.id, gearId: gear.target.id, slot: usedSlot }] },
      }),
    ],
    expect.any(Function),
  )
})

it('keeps sorting the reserve from changing any mounting', () => {
  const { onReview } = setup()
  fireEvent.change(screen.getByRole('combobox', { name: /sort reserves|reserve nach/i }), {
    target: { value: 'moving_time_s' },
  })
  fireEvent.change(screen.getByRole('combobox', { name: /sort reserves|reserve nach/i }), { target: { value: '' } })
  expect(onReview).not.toHaveBeenCalled()
})

it('offers the elongation action alone for an unmeasured chain, shows a measured zero and flags the limit', () => {
  const { onMeasure } = setup()
  const reserveRow = memberRow(b.name)
  expect(within(reserveRow).queryByText(/elongation|längung(?! erfassen)/i)).toBeNull()
  fireEvent.click(within(reserveRow).getByRole('button', { name: /längung.*erfassen|elongation/i }))
  expect(onMeasure).toHaveBeenCalledWith(b.target, expect.objectContaining({ key, unit: '%', direction: 'increasing' }))
  expect(onMeasure.mock.calls[0]?.[1].seriesId).toBeUndefined()
  const activeRow = memberRow(a.name)
  expect(within(activeRow).getByText(/0[.,]00\s?%/)).toBeTruthy()
  expect(within(activeRow).queryByText(/limit reached|längungsgrenze erreicht/i)).toBeNull()
})

it('flags an elongation exactly at the limit and clears the flag after a correction below it', () => {
  const measured = (value: number, warning: boolean): RotationMemberView => ({
    ...active,
    measurement: {
      ...active.measurement!,
      latest: { id: 'measure-a', seriesId: 'series-a', at: initial, order: 1, value },
      warning,
    },
  })
  const view = (row: RotationMemberView) => (
    <Rotation {...setupProps({ rotations: [{ ...group, rows: [reserve, row, rejected] }] })} />
  )
  const { rerender } = render(view(measured(0.5, true)))
  expect(within(memberRow(a.name)).getByText('0.50 %', { selector: 'strong' })).toBeTruthy()
  expect(screen.getByText(/limit reached|längungsgrenze erreicht/i)).toBeTruthy()
  rerender(view(measured(0.4, false)))
  expect(within(memberRow(a.name)).getByText('0.40 %', { selector: 'strong' })).toBeTruthy()
  expect(screen.queryByText(/limit reached|längungsgrenze erreicht/i)).toBeNull()
})

it('focuses the followed group and can leave the title to the surrounding view', () => {
  const second = { ...group, id: 'rotation-b', position: otherSlot, name: 'Auxiliary chains' }
  const view = (focusId?: string) => (
    <Rotation {...setupProps({ rotations: [group, second], focusId, showTitle: false })} />
  )
  const { rerender } = render(view())
  expect(screen.queryByRole('heading', { level: 2 })).toBeNull()
  expect(document.activeElement).toBe(document.body)
  rerender(view('rotation-b'))
  expect(screen.getByRole('region', { name: 'Auxiliary chains' })).toHaveFocus()
  rerender(view('rotation-a'))
  expect(screen.getByRole('region', { name: 'Training chains' })).toHaveFocus()
})

it('keeps the title when the rotation stands alone', () => {
  render(<Rotation {...setupProps()} />)
  expect(screen.getByRole('heading', { level: 2 })).toBeTruthy()
})

it('explains rotation groups when there are none and opens the editor from the empty state', () => {
  setup({ rotations: [] })
  expect(screen.getAllByRole('button')).toHaveLength(1)
  expect(screen.getByText(/rotation group lets you take turns|Rotationsgruppe wechselst du/i)).toBeTruthy()
  fireEvent.click(
    screen.getByRole('button', { name: /create the first rotation group|erste rotationsgruppe anlegen/i }),
  )
  expect(screen.getByRole('dialog')).toBeTruthy()
})

it('only explains rotation groups when the page is read-only', () => {
  setup({ rotations: [], readOnly: true })
  expect(screen.queryByRole('button', { name: /first rotation group|erste rotationsgruppe/i })).toBeNull()
})

function setupProps(overrides: Partial<RotationProps> = {}): RotationProps {
  return {
    gear,
    inventory: [a, b, incompatible, newChain],
    rotations: [group],
    onReview: vi.fn(),
    onNewPart: vi.fn(),
    ...overrides,
  }
}

function combined(open: 'tasks' | 'rotation' = 'tasks') {
  const onReview = vi.fn()
  const rows: CareRow[] = [
    { name: 'Training equipment', target: gear.target, care: null },
    { name: b.name, number: b.number, target: b.target, care: null },
  ]
  const notice = {
    id: group.id,
    kind: 'rotation' as const,
    state: 'due' as const,
    target: gear.target,
    gearId: gear.target.id,
    name: 'Chain change',
    rotation: {
      id: group.id,
      target: gear.target,
      metric: 'distance_m' as const,
      limit: 500_000,
      minimum: 500_000,
      complete: true,
    },
  }
  render(
    <WorkshopMaintenance
      rows={rows}
      zone="UTC"
      now="2026-03-10T10:00:00Z"
      tab={open === 'tasks' ? undefined : open}
      notices={{
        counts: countNotices([notice]),
        matches: 1,
        rows: [notice],
      }}
      onReview={onReview}
      rotation={({ focusId, edit }) => (
        <Rotation
          {...setupProps({ focusId, showTitle: false })}
          onMeasure={(target, options) =>
            edit({ kind: 'point', target, seriesId: options.seriesId, preset: { ...options, name: 'Elongation' } })
          }
        />
      )}
    />,
  )
  return { onReview }
}

it('follows a rotation notice into the rotation tab and focuses its group', () => {
  combined()
  fireEvent.click(screen.getByRole('button', { name: 'Chain change' }))
  expect(screen.getByRole('region', { name: 'Training chains' })).toHaveFocus()
  expect(screen.queryAllByRole('heading', { level: 2 })).toHaveLength(0)
})

it('records an elongation for a reserve chain with percent and rising direction preselected', () => {
  const { onReview } = combined('rotation')
  const reserveRow = memberRow(b.name)
  fireEvent.click(within(reserveRow).getByRole('button', { name: /längung.*erfassen|elongation/i }))
  const dialog = within(screen.getByRole('dialog'))
  expect(dialog.getByLabelText('Einheit')).toHaveValue('%')
  expect(dialog.getByLabelText('Verschleißrichtung')).toHaveValue('increasing')
  fireEvent.change(dialog.getByLabelText('Messwert in %'), { target: { value: '0' } })
  fireEvent.click(dialog.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(onReview.mock.calls[0]?.[0]).toMatchObject([
    { target: b.target, data: { service: { series: { key, unit: '%', direction: 'increasing' } } } },
    { target: b.target, data: { service: { point: { value: 0 } } } },
  ])
})

describe('chains that can join', () => {
  const speedGear: WorkshopRow = {
    ...gear,
    definition: {
      ...gear.definition!,
      numbers: { 'bike.speeds': 12 },
      template: {
        ...gear.definition!.template!,
        slots: gear.definition!.template!.slots.map(slot => ({ ...slot, speedAttribute: 'bike.speeds' })),
      },
    },
  }
  const chain = (id: string, speeds?: number, today: Partial<WorkshopRow['today']> = {}): WorkshopRow => ({
    ...item(id, id, 1),
    number: undefined,
    today: { ...location, ...today },
    identity: {
      name: id,
      typeKey: 'bike.chain',
      attributes: speeds ? { 'bike.speeds': speeds } : undefined,
      definition: {
        target: { kind: 'part', id },
        typeKey: 'bike.chain',
        numbers: speeds ? { 'bike.speeds': speeds } : undefined,
      },
    },
  })
  const tourer: WorkshopRow = { ...gear, target: { kind: 'gear', id: 'tourer' }, name: 'Tourer' }
  const inventory = [
    speedGear,
    tourer,
    chain('Fits', 12),
    chain('Narrow', 11),
    chain('Unmarked'),
    chain('Away', 12, { state: 'mounted', gearId: 'tourer', free: false }),
    { ...chain('Imported', 12), review: 'pending_review' },
    { ...chain('Pedals'), typeKey: 'bike.pedals' },
  ]

  it('shows where each chain is and locks the ones that cannot join with the reason', () => {
    setup({ gear: speedGear, inventory, rotations: [] })
    fireEvent.click(screen.getByRole('button', { name: /create the first|erste rotationsgruppe/i }))
    const box = (name: string) => screen.getByRole('checkbox', { name })
    expect(box('Fits')).toBeEnabled()
    expect(box('Fits')).toHaveAccessibleDescription(/12-(speed|fach)/)
    expect(box('Narrow')).toBeDisabled()
    expect(box('Narrow')).toHaveAccessibleDescription(/11-(speed|fach).*12-(speed|fach)/)
    expect(box('Away')).toBeDisabled()
    expect(box('Away')).toHaveAccessibleDescription(/(mounted on|montiert an) Tourer/i)
    expect(box('Imported')).toBeDisabled()
    expect(box('Imported')).toHaveAccessibleDescription(/not confirmed|nicht bestätigt/i)
    expect(screen.queryByRole('checkbox', { name: 'Pedals' })).toBeNull()
  })

  it('asks for a missing number of speeds, records it with the group and keeps the inputs until it is saved', () => {
    const { onReview } = setup({ gear: speedGear, inventory, rotations: [] })
    fireEvent.click(screen.getByRole('button', { name: /create the first|erste rotationsgruppe/i }))
    fireEvent.click(screen.getByRole('checkbox', { name: 'Unmarked' }))
    const submit = screen.getByRole('button', { name: /änderungen prüfen/i })
    expect(submit).toBeDisabled()
    expect(submit).toHaveAccessibleDescription(/number of speeds of Unmarked|Gangzahl von Unmarked/i)
    const speeds = screen.getByRole('textbox', { name: /speeds of Unmarked|gangzahl von Unmarked/i })
    fireEvent.change(speeds, { target: { value: '11' } })
    expect(screen.getByRole('alert')).toHaveTextContent(/11.*12/)
    expect(submit).toBeDisabled()
    expect(submit).toHaveAccessibleDescription(/Unmarked: 11.*12/)
    fireEvent.change(speeds, { target: { value: '12' } })
    fireEvent.click(submit)
    const [changes, committed] = onReview.mock.lastCall!
    expect(changes).toMatchObject([
      { kind: 'edit', target: { id: 'Unmarked' }, data: { identity: { attributes: { 'bike.speeds': 12 } } } },
      { kind: 'rotation', data: { rotation: { kind: 'create', group: { memberIds: ['Unmarked'] } } } },
    ])
    // Leaving the preview returns to the filled-in form; only saving closes it.
    expect(speeds).toHaveValue('12')
    act(() => committed())
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('names the open number of speeds at the reserve and records it with the swap', () => {
    const open: RotationMemberView = {
      ...reserve,
      partId: 'Unmarked',
      candidate: { selectable: true, confirmations: ['unknownSpeed'] },
    }
    const { onReview } = setup({
      gear: speedGear,
      inventory: [...inventory, a],
      rotations: [{ ...group, nextPartId: undefined, noSuggestionReason: 'noEligibleReserve', rows: [active, open] }],
    })
    expect(memberRow('Unmarked')).toHaveTextContent(/number of speeds not confirmed|gangzahl noch nicht bestätigt/i)
    fireEvent.click(screen.getByRole('button', { name: /swap to Unmarked|auf Unmarked/i }))
    const dialog = within(screen.getByRole('dialog'))
    const submit = dialog.getByRole('button', { name: /änderungen prüfen/i })
    expect(submit).toBeDisabled()
    fireEvent.change(dialog.getByRole('textbox', { name: /speeds of|gangzahl von/i }), { target: { value: '12' } })
    fireEvent.click(submit)
    expect(onReview.mock.lastCall![0]).toMatchObject([
      { kind: 'edit', target: { id: 'Unmarked' } },
      { kind: 'move', data: { moves: [{ partId: a.target.id }, { partId: 'Unmarked' }] } },
    ])
  })
})

it('asks when a chain was swapped and keeps the entries until the swap is saved', () => {
  const { onReview } = setup()
  fireEvent.click(screen.getAllByRole('button', { name: new RegExp(`swap to ${b.name}|auf ${b.name}`, 'i') })[0])
  const dialog = within(screen.getByRole('dialog'))
  expect(onReview).not.toHaveBeenCalled()
  const mode = dialog.getByRole('combobox', { name: /effective time|zeitpunkt/i })
  fireEvent.change(mode, { target: { value: 'date' } })
  const submit = dialog.getByRole('button', { name: /änderungen prüfen/i })
  fireEvent.change(dialog.getByLabelText(/^(date|datum)$/i), { target: { value: '' } })
  expect(submit).toBeDisabled()
  // The mounted chain went on in March, so it cannot come off before.
  fireEvent.change(dialog.getByLabelText(/^(date|datum)$/i), { target: { value: '2026-02-10' } })
  expect(submit).toHaveAccessibleDescription(new RegExp(`${a.name}.*(since|seit)`, 'i'))
  expect(submit).toBeDisabled()
  fireEvent.change(dialog.getByLabelText(/^(date|datum)$/i), { target: { value: '2026-03-10' } })
  fireEvent.change(dialog.getByLabelText(/^(time|uhrzeit)$/i), { target: { value: '18:30' } })
  fireEvent.click(submit)
  const [changes, committed] = onReview.mock.lastCall!
  expect(changes).toEqual([
    expect.objectContaining({
      kind: 'move',
      at: '2026-03-10T18:30:00.000Z',
      data: expect.objectContaining({
        moves: [{ partId: a.target.id }, { partId: b.target.id, gearId: gear.target.id, slot: usedSlot }],
      }),
    }),
  ])
  // Leaving the preview returns to the dialog as it was filled in.
  expect(mode).toHaveValue('date')
  act(() => committed())
  expect(screen.queryByRole('dialog')).toBeNull()
})

it('says what dismissing a review point leaves as it is', () => {
  render(
    <RotationImpact
      operations={[
        {
          id: 'op',
          kind: 'rotation',
          target: gear.target,
          data: {
            rotation: {
              kind: 'dismiss',
              point: { kind: 'chain_rotation_groups', id: 'g', code: 'rotation_history_incomplete' },
            },
          },
        } as unknown as WorkshopOperation,
      ]}
    />,
  )
  expect(screen.getByRole('region')).toHaveTextContent(/dismiss case|prüffall verwerfen/i)
})
