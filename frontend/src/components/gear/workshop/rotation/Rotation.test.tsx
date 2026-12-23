import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { WorkshopOperation, RotationMemberView, RotationUsage, RotationView, WorkshopRow } from '@/api/workshop'
import { RotationImpact } from './RotationImpact'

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
