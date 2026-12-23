import { render, screen, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { WorkshopLocation, WorkshopRow } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import type { ComponentType } from '@/lib/generatedGearSchema'
import { PartGroups } from './PartRows'
import type { WorkshopTemplate } from '@/lib/generatedGearSchema'

vi.mock('@/lib/gearSchema', async () => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { useGearSchema: () => gearSchema }
})
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'synthetic-owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

const types = new Map<string, ComponentType>(
  [
    { key: 'bike.fork', group: 'chassis', labelDe: 'Gabel', labels: { de: 'Fork', en: 'Fork' } },
    { key: 'bike.wheel', group: 'wheels', labelDe: 'Laufrad', labels: { de: 'Wheel', en: 'Wheel' } },
    { key: 'bike.tire', group: 'wheels', labelDe: 'Reifen', labels: { de: 'Tire', en: 'Tire' } },
    { key: 'bike.chain', group: 'drive', labelDe: 'Kette', labels: { de: 'Chain', en: 'Chain' } },
    { key: 'shoes.laces', group: 'general', labelDe: 'Senkel', workshop: { scopes: ['shoes'] } },
  ].map(type => [type.key, type]),
)

function part(id: string, name: string, typeKey: string, location: Partial<WorkshopLocation>): WorkshopRow {
  const where = { state: 'mounted', free: false, active: true, reminders: true, ...location } as const
  return {
    target: { kind: 'part', id },
    name,
    typeKey,
    review: 'none',
    today: where,
    at: where,
    totals: {},
    lifetime: {},
  }
}

function show(rows: WorkshopRow[], extra: { gearId?: string; template?: WorkshopTemplate } = {}) {
  return render(
    <PartGroups
      rows={rows}
      onSelect={vi.fn()}
      types={types}
      zone="UTC"
      mount="current"
      equipmentNames={new Map([['trail', 'Trail bike']])}
      isCollapsed={() => false}
      onToggle={vi.fn()}
      expandResults={false}
      template={extra.template}
      gearId={extra.gearId}
    />,
  )
}

const groupNames = () =>
  screen.getAllByRole('heading', { level: 3 }).map(heading => heading.textContent?.replace(/\s*\(\d+\)$/, ''))

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

it('orders part groups by the catalog, unknown types last', () => {
  show([
    part('chain', 'Chain', 'bike.chain', { gearId: 'trail' }),
    part('own', 'Mystery part', 'own.thing', { state: 'stored', free: true }),
    part('tire', 'Tire', 'bike.tire', { gearId: 'trail' }),
    part('fork', 'Fork', 'bike.fork', { gearId: 'trail' }),
  ])
  expect(groupNames()).toEqual(['Chassis', 'Wheels', 'Drivetrain', 'Other parts'])
})

it('keeps the groups of the catalog on an equipment with other groups, with or without a position', () => {
  const template = {
    key: 'bike',
    labels: { de: 'Bike', en: 'Bike' },
    groups: { mine: { de: 'Mine', en: 'Mine' } },
    slots: [
      { key: 'tire_front', componentType: 'bike.tire', group: 'mine' },
      { key: 'chain', componentType: 'bike.chain', group: 'mine' },
    ],
  }
  show(
    [
      part('chain', 'Chain', 'bike.chain', { gearId: 'trail', slot: 'chain' }),
      part('tire', 'Tire', 'bike.tire', { gearId: 'trail', slot: 'tire_front' }),
      part('spare', 'Tire without position', 'bike.tire', { gearId: 'trail' }),
    ],
    { gearId: 'trail', template },
  )
  expect(groupNames()).toEqual(['Wheels', 'Drivetrain'])
})

it('names where a mounted part is on the account lists', () => {
  show([
    part('wheel', 'Front wheel', 'bike.wheel', { gearId: 'trail' }),
    part('tire', 'Front tire', 'bike.tire', { gearId: 'trail', parentId: 'wheel' }),
    part('spare', 'Spare tire', 'bike.tire', { state: 'stored', free: true }),
  ])
  const wheels = screen.getByRole('heading', { name: /Wheel/ }).closest('section') as HTMLElement
  // A mounted part without a position is named by its type where a position would stand, not as mounted.
  expect(within(wheels).getByText('Trail bike · Wheel')).toBeInTheDocument()
  // Below its assembly the tire need not name the assembly again.
  expect(within(wheels).getByText('Trail bike · Tire')).toBeInTheDocument()
  expect(within(wheels).getByText('Tire · Stored')).toBeInTheDocument()
})

it('names a position from the template that has it on lists across equipment', () => {
  show([part('tire', 'Front tire', 'bike.tire', { gearId: 'trail', position: 'tire_front', slot: 'tire_front' })])
  expect(screen.getByText(/^Trail bike · Tire · Front tire$/)).toBeInTheDocument()
})

it('names type and position once when both read the same', () => {
  show([part('spare', 'Winter tread', 'bike.tire', { gearId: 'trail', position: 'Tire', slot: 'Tire' })])
  expect(screen.getByText('Trail bike · Tire')).toBeInTheDocument()
})
