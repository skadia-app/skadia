import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { WorkshopDirectSpan } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { operation, records, workshopRow } from '@/test/workshopDetailFixtures'
import { MoveCorrections } from '../history/MoveCorrections'
import { ConversionEditor } from './ConversionEditor'
import { MountingEditor } from './MountingEditor'
import { StartEditor } from './StartEditor'

const hooks = vi.hoisted(() => ({ records: vi.fn() }))
vi.mock('../useRecords', async importOriginal => ({
  ...(await importOriginal<typeof import('../useRecords')>()),
  useRecords: hooks.records,
}))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})

const left = 'shift_lever_left'
const right = 'shift_lever_right'
const start = '2026-01-01T00:00:00Z'
const lever = workshopRow('part', 'lever', 'Lever', { typeKey: 'bike.trigger' })
const bike = workshopRow('gear', 'bike', 'Bike', {
  typeKey: 'bike.road',
  bikeSlots: [left, right].map(key => ({ key, componentType: 'bike.shift_lever' })),
})
const custom = workshopRow('gear', 'custom', 'Custom', {
  typeKey: bike.typeKey,
  definition: {
    target: { kind: 'gear', id: 'custom' },
    typeKey: bike.typeKey,
    template: {
      key: 'personal.custom',
      labels: { de: 'Eigene', en: 'Custom' },
      slots: [{ key: 'controls', componentType: lever.typeKey, multiple: true }],
    },
  },
})
const props = { zone: 'UTC', inventory: [bike, custom, lever], onReview: vi.fn(), onClose: vi.fn() }
const submit = () => screen.getByRole('button', { name: 'Review changes' })
const changes = () => props.onReview.mock.lastCall?.[0]
function field(label: string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } })
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.clearAllMocks()
})

it.each([undefined, 'legacy'])(
  'retimes the original mounting with local key %s without repeating the later precision',
  slot => {
    const recorded: WorkshopDirectSpan = {
      partId: 'lever',
      gearId: 'bike',
      start,
      slot,
      bikePosition: right,
      positionReason: 'precision',
    }
    render(<MountingEditor {...props} row={lever} recorded={recorded} />)
    expect(submit()).toBeDisabled()
    field('Start', '2026-02-01')
    fireEvent.click(submit())
    expect(changes()).toEqual([
      {
        kind: 'mounting',
        target: lever.target,
        at: '2026-02-01T00:00:00.000Z',
        data: { mounting: { start, gearId: 'bike', ...(slot ? { slot } : {}), bikePosition: right } },
      },
    ])
  },
)

it('does not backfill an unknown side from the current part attributes on a date correction', () => {
  const recorded = { partId: 'lever', gearId: 'custom', start, slot: 'controls' }
  const row = { ...lever, attributes: { 'position.left_right': 'left' } }
  render(<MountingEditor {...props} row={row} recorded={recorded} />)
  expect(screen.getByLabelText('Mounting side')).toHaveValue('')
  field('Start', '2026-02-01')
  fireEvent.click(submit())
  expect(changes()[0].data.mounting).toEqual({ start, gearId: 'custom', slot: 'controls' })
})

it('allows changing just the side on the same personal slot', () => {
  const recorded = { partId: 'lever', gearId: 'custom', start, slot: 'controls', bikePosition: left }
  render(<MountingEditor {...props} row={lever} recorded={recorded} />)
  expect(submit()).toBeDisabled()
  field('Mounting side', right)
  fireEvent.click(submit())
  expect(changes()[0].data.mounting).toEqual({ start, gearId: 'custom', slot: 'controls', bikePosition: right })
})

it('requires a new side at a neutral slot and keeps it separate from its local name', () => {
  render(<MountingEditor {...props} row={lever} gearId="bike" initialAt={start} />)
  field('Position', left)
  expect(submit()).toBeEnabled()
  field('Equipment', 'gear:custom')
  expect(screen.getByLabelText('Position')).toHaveValue('controls')
  expect(submit()).toBeDisabled()
  field('Mounting side', right)
  fireEvent.click(submit())
  expect(changes()[0].data.mounting).toEqual({ gearId: 'custom', slot: 'controls', bikePosition: right })
})

it('omits a blocked handlebar slot from new choices while retaining the recorded placement', () => {
  const outer = workshopRow('gear', 'bike', 'Bike', {
    typeKey: bike.typeKey,
    definition: {
      target: bike.target,
      typeKey: bike.typeKey,
      template: {
        key: 'personal.outer',
        labels: { de: 'Rad', en: 'Bike' },
        slots: [{ key: 'bar', componentType: 'bike.handlebar', omits: [left] }],
      },
    },
  })
  const bar = workshopRow('part', 'bar', 'Blocked bar', {
    typeKey: 'bike.handlebar',
    at: { ...lever.at, gearId: 'bike', slot: 'bar' },
    bikeSlots: bike.bikeSlots?.filter(slot => slot.key === left),
  })
  const inventory = [outer, bar, lever]
  const { unmount } = render(<MountingEditor {...props} inventory={inventory} row={lever} initialAt={start} />)
  expect(screen.queryByRole('option', { name: /Blocked bar/ })).toBeNull()
  unmount()
  const recorded = { partId: 'lever', parentId: 'bar', start, slot: left, bikePosition: left }
  render(<MountingEditor {...props} inventory={inventory} row={lever} recorded={recorded} />)
  expect(screen.getByLabelText('Position')).toHaveValue(left)
  field('Start', '2026-02-01')
  fireEvent.click(submit())
  expect(changes()[0].data.mounting).toMatchObject({ start, parentId: 'bar', slot: left, bikePosition: left })
})

it('keeps the selected side in a conversion move and leaves removal unpositioned', () => {
  const source = workshopRow('gear', 'source', 'Imported lever', {
    typeKey: lever.typeKey,
    classification: 'componentOnly',
  })
  render(<ConversionEditor {...props} source={source} />)
  fireEvent.click(screen.getByLabelText('Create a stored part'))
  fireEvent.click(screen.getByRole('button', { name: 'Add confirmed mounting' }))
  field('Equipment', 'gear:custom')
  field('Start', '2026-02-01')
  fireEvent.click(screen.getByLabelText('Specify an end'))
  field('End', '2026-02-02')
  expect(submit()).toBeDisabled()
  field('Mounting side', left)
  fireEvent.click(submit())
  expect(changes()[1].data.moves).toEqual([
    { partId: 'converted-part', gearId: 'custom', slot: 'controls', bikePosition: left },
  ])
  expect(changes()[2].data.moves).toEqual([{ partId: 'converted-part' }])
})

it('requires a side for presumed parts at the common start', () => {
  hooks.records.mockReturnValue(records({ evidence: [] }))
  const presumed = { ...lever, today: { ...lever.today, presumedGearId: 'custom' } }
  render(<StartEditor {...props} gear={custom} inventory={[custom, presumed]} />)
  field('Start', '2026-02-01')
  fireEvent.click(screen.getByRole('checkbox', { name: /Lever/ }))
  expect(submit()).toBeDisabled()
  field('Mounting side', left)
  fireEvent.click(submit())
  expect(changes()[1].data.mounting).toEqual({ gearId: 'custom', slot: 'controls', bikePosition: left })
})

it('drops the original side confirmation when a correction changes the side or holder', () => {
  const moves = [
    { partId: 'lever', gearId: 'bike', slot: left, bikePosition: left, positionReason: 'mount', correctSide: true },
  ]
  const op = { ...operation('move', 'move', start), target: lever.target, data: { moves } }
  const onChange = vi.fn()
  hooks.records.mockReturnValue(records({ items: props.inventory }))
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MoveCorrections
        operation={op}
        moves={moves}
        at={start}
        rows={props.inventory}
        onChange={onChange}
        onProblems={vi.fn()}
      />
    </QueryClientProvider>,
  )
  field('Position', right)
  expect(onChange.mock.lastCall?.[0]).toStrictEqual([
    { partId: 'lever', gearId: 'bike', parentId: undefined, slot: right, bikePosition: right },
  ])
  field('Mount on', 'gear:custom')
  expect(onChange.mock.lastCall?.[0][0]).not.toHaveProperty('correctSide')
})

it('records remote sides separately from a personal slot and from shifter sides', () => {
  const remote = workshopRow('part', 'remote', 'Remote', { typeKey: 'bike.handlebar_remote' })
  const slot = 'handlebar_remote_left'
  const bike = {
    ...custom,
    definition: {
      ...custom.definition!,
      template: {
        ...custom.definition!.template!,
        slots: [{ key: slot, componentType: remote.typeKey, multiple: true }],
      },
    },
  }
  render(<MountingEditor {...props} inventory={[bike, remote]} row={remote} gearId="custom" initialAt={start} />)
  expect(screen.getByLabelText('Position')).toHaveValue(slot)
  expect(submit()).toBeDisabled()
  field('Mounting side', 'handlebar_remote_right')
  fireEvent.click(submit())
  expect(changes()[0].data.mounting).toEqual({ gearId: 'custom', slot, bikePosition: 'handlebar_remote_right' })
})

it('corrects one of two same-side remotes without moving the other', () => {
  const typeKey = 'bike.handlebar_remote'
  const devices = ['first', 'second'].map(id => workshopRow('part', id, id, { typeKey }))
  const slots = ['handlebar_remote_left', 'handlebar_remote_right']
  const holder = { ...bike, bikeSlots: slots.map(key => ({ key, componentType: typeKey, multiple: true })) }
  const moves = devices.map(({ target }) => ({
    partId: target.id,
    gearId: 'bike',
    slot: slots[0],
    bikePosition: slots[0],
  }))
  const op = { ...operation('move', 'move', start), target: devices[0].target, data: { moves } }
  const onChange = vi.fn()
  const items = [holder, ...devices]
  hooks.records.mockReturnValue(records({ items }))
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MoveCorrections operation={op} moves={moves} at={start} rows={items} onChange={onChange} onProblems={vi.fn()} />
    </QueryClientProvider>,
  )
  fireEvent.change(screen.getAllByLabelText('Position')[1], { target: { value: slots[1] } })
  expect(onChange.mock.lastCall?.[0]).toEqual([moves[0], { ...moves[1], slot: slots[1], bikePosition: slots[1] }])
})
