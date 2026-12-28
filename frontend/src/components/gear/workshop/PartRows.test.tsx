import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { WorkshopCounter, WorkshopLocation, WorkshopMetric, WorkshopRow } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import type { ComponentType } from '@/lib/generatedGearSchema'
import { PartGroups, PartTable } from './PartRows'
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

function show(
  rows: WorkshopRow[],
  extra: { gearId?: string; template?: WorkshopTemplate; metrics?: WorkshopMetric[] } = {},
) {
  return render(
    <PartGroups
      rows={rows}
      onSelect={vi.fn()}
      metrics={extra.metrics ?? []}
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

it('says what the figures without a heading count', () => {
  const reading = (value: number, certainty = 'exact') => ({ value, minimum: value, certainty }) as WorkshopCounter
  const lace = part('lace', 'Lace', 'shoes.laces', { gearId: 'trail' })
  const totals = {
    activity_count: reading(8),
    elevation_gain_m: reading(500),
    elevation_loss_m: reading(500, 'minimum'),
  }
  show([{ ...lace, totals }], { metrics: ['activity_count', 'elevation_gain_m', 'elevation_loss_m'] })
  for (const text of ['8 runs', '↑ 500 m', '↓ ≥ 500 m']) expect(screen.getByText(text)).toBeInTheDocument()
})

it('names the assembly of a mounted part in the table', () => {
  render(
    <PartTable
      rows={[
        part('wheel', 'Front wheel', 'bike.wheel', { state: 'stored', free: true }),
        part('tire', 'Rear tire', 'bike.tire', { state: 'stored', parentId: 'wheel' }),
      ]}
      onSelect={vi.fn()}
      metrics={[]}
      types={types}
      zone="UTC"
      mount="current"
      template={undefined}
      onSort={vi.fn()}
    />,
  )
  expect(screen.getByText('Tire · Stored · Front wheel')).toBeInTheDocument()
})

it('shows the local place and recorded side on a stored handlebar', () => {
  const bar = part('bar', 'Spare handlebar', 'bike.handlebar', { state: 'stored', free: true })
  bar.definition = {
    target: bar.target,
    typeKey: bar.typeKey,
    template: {
      key: 'personal.controls',
      labels: { de: 'Bedienung', en: 'Controls' },
      slots: [{ key: 'shared_levers', componentType: 'bike.shift_lever', labels: { de: 'Griff', en: 'Cockpit' } }],
    },
  }
  const lever = part('shifter', 'Trigger', 'bike.trigger', {
    state: 'stored',
    parentId: 'bar',
    slot: 'shared_levers',
    bikePosition: 'shift_lever_left',
  })
  const unclear = part('legacy', 'Legacy lever', 'bike.shift_lever', {
    state: 'stored',
    parentId: 'bar',
    slot: 'shared_levers',
  })
  unclear.attributes = { 'position.left_right': 'right' }
  render(
    <PartTable
      rows={[bar, lever, unclear]}
      onSelect={vi.fn()}
      metrics={[]}
      types={types}
      zone="UTC"
      mount="current"
      template={undefined}
      onSort={vi.fn()}
    />,
  )
  expect(screen.getByText(/Stored · Spare handlebar · .*Cockpit · Left shifter/)).toBeInTheDocument()
  expect(screen.getByText(/Stored · Spare handlebar · .*Cockpit · Side unknown/)).toBeInTheDocument()
  expect(screen.queryByText(/Right shifter|shared_levers/)).toBeNull()
})

it('names a position from the template that has it on lists across equipment', () => {
  show([part('tire', 'Front tire', 'bike.tire', { gearId: 'trail', position: 'tire_front', slot: 'tire_front' })])
  expect(screen.getByText(/^Trail bike · Tire · Front tire$/)).toBeInTheDocument()
})

it('shows the age of a part', () => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2027-06-15T10:00:00Z'))
  try {
    const tire = {
      ...part('tire', 'Tire', 'bike.tire', { gearId: 'trail' }),
      age: { since: '2026-03-01', basis: 'purchase' },
    }
    show([tire, part('fork', 'Fork', 'bike.fork', { gearId: 'trail' })])
    const age = screen.getByText('Age: 1 year 3 months')
    expect(age.getAttribute('title')).toBe('bought on Mar 1, 2026')
    expect(screen.queryByText(/^Age:/, { selector: 'span' })).toBe(age)
  } finally {
    vi.useRealTimers()
  }
})

it('shows the latest chain elongation, also in stock', () => {
  const chain = {
    ...part('chain', 'Chain', 'bike.chain', { state: 'stored', free: true }),
    care: {
      definitions: [],
      tasks: [],
      forecasts: null,
      series: null,
      measurements: [
        {
          id: 'wear',
          key: 'chain_elongation',
          unit: '%',
          direction: 'increasing' as const,
          target: { kind: 'part', id: 'chain' },
          warning: false,
          latest: { id: 'p1', seriesId: 'wear', at: '2027-06-01T08:00:00Z', order: 1, value: 0.45 },
        },
      ],
    },
  }
  show([chain, part('other', 'Spare chain', 'bike.chain', { state: 'stored', free: true })])
  expect(screen.getAllByText(/^Elongation: /).map(item => item.textContent)).toEqual(['Elongation: 0.45 %'])
})

it('offers the swap in the row of each part mounted on the equipment and leaves planning to the opened part', () => {
  const onChange = vi.fn()
  const chain = part('chain', 'Trail chain', 'bike.chain', { gearId: 'trail' })
  const moved = part('moved', 'Moved chain', 'bike.chain', { gearId: 'other' })
  render(
    <PartGroups
      rows={[chain, moved]}
      onSelect={vi.fn()}
      onChange={onChange}
      metrics={[]}
      maintenance={new Map([['chain', { tasks: [], hasRecurring: false }]])}
      types={types}
      zone="UTC"
      mount="period"
      gearId="trail"
      template={undefined}
      isCollapsed={() => false}
      onToggle={vi.fn()}
      expandResults={false}
    />,
  )
  expect(screen.queryByText(/no regular maintenance planned/i)).toBeNull()
  expect(screen.queryByRole('button', { name: /swap.*Moved chain/i })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: /swap.*Trail chain/i }))
  expect(onChange).toHaveBeenCalledWith('swap', chain)
})

it('names type and position once when both read the same', () => {
  show([part('spare', 'Winter tread', 'bike.tire', { gearId: 'trail', position: 'Tire', slot: 'Tire' })])
  expect(screen.getByText('Trail bike · Tire')).toBeInTheDocument()
})

it('counts what is due on a group only while its parts are hidden', () => {
  const chain = part('chain', 'Chain 12', 'bike.chain', { gearId: 'trail' })
  const maintenance = new Map([['chain', { tasks: [{ id: 'clean', label: 'Clean', state: 'due' as const }] }]])
  const onToggle = vi.fn<(key: string) => void>()
  const groups = (collapsed: string[]) => (
    <PartGroups
      rows={[chain]}
      onSelect={vi.fn()}
      metrics={[]}
      types={types}
      zone="UTC"
      mount="current"
      equipmentNames={new Map()}
      isCollapsed={key => collapsed.includes(key)}
      onToggle={onToggle}
      expandResults={false}
      maintenance={maintenance}
      template={undefined}
    />
  )
  const { rerender } = render(groups([]))
  expect(screen.getByText('Clean')).toBeInTheDocument()
  expect(screen.queryByText('1 due now')).toBeNull()
  fireEvent.click(screen.getByRole('button', { expanded: true }))
  rerender(groups([onToggle.mock.lastCall![0]]))
  expect(screen.getByText('1 due now')).toBeInTheDocument()
})
