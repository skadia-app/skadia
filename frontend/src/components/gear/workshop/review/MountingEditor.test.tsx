import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopDirectSpan } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { records, workshopRow } from '@/test/workshopDetailFixtures'
import { MountingEditor } from './MountingEditor'
import { StartEditor } from './StartEditor'

const hooks = vi.hoisted(() => ({ records: vi.fn() }))
vi.mock('../useRecords', async importOriginal => ({
  ...(await importOriginal<typeof import('../useRecords')>()),
  useRecords: hooks.records,
}))
vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})

const unclear = { state: 'unknown', free: false, active: false, reminders: true, presumedGearId: 'bike' } as const
const bike = workshopRow('gear', 'bike', 'Trail bike', { typeKey: 'bike.road' })
const other = workshopRow('gear', 'other', 'Road bike', { typeKey: 'bike.road' })
const wheel = workshopRow('part', 'wheel', 'Wheel', { typeKey: 'bike.wheel', number: 2 })
const chain = workshopRow('part', 'chain', 'Chain', { number: 3, today: unclear, at: unclear })
const onReview = vi.fn()
const onClose = vi.fn()

function field(label: string | RegExp, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } })
}
const submit = () => screen.getByRole('button', { name: 'Review changes' }) as HTMLButtonElement
const sent = () => onReview.mock.lastCall?.[0].map(({ kind, at, target, data }: never) => ({ kind, at, target, data }))

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.clearAllMocks()
})

describe('MountingEditor', () => {
  function show(row = chain, recorded?: WorkshopDirectSpan) {
    render(
      <MountingEditor
        row={row}
        gearId={recorded ? undefined : 'bike'}
        recorded={recorded}
        zone="Europe/Berlin"
        inventory={[bike, other, wheel, chain]}
        onClose={onClose}
        onReview={onReview}
      />,
    )
  }

  it('adds a mounting from the local start of the day at the only position that fits', () => {
    show()
    expect(screen.getByRole('dialog', { name: 'Add past mounting: Chain #3' })).toHaveTextContent(
      'Presumably on Trail bike',
    )
    const position = screen.getByLabelText('Position') as HTMLSelectElement
    expect(position.selectedOptions[0].text).toBe('Chain')
    expect(submit().disabled).toBe(true)
    field('Start', '2026-03-29')
    fireEvent.click(submit())
    expect(sent()).toEqual([
      {
        kind: 'mounting',
        at: '2026-03-28T23:00:00.000Z',
        target: chain.target,
        data: { mounting: { gearId: 'bike', slot: 'chain' } },
      },
    ])
    // Going back from the preview finds the editor as it was; saving closes it.
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.getByLabelText('Start')).toHaveValue('2026-03-29')
    onReview.mock.lastCall?.[1]()
    expect(onClose).toHaveBeenCalledOnce()
  })

  it('settles the part type first, valid from the mounting or from an earlier day', () => {
    show({ ...chain, typeKey: 'Imported text' })
    expect(screen.getByText('Text from the import: “Imported text”')).toBeInTheDocument()
    const type = screen.getByLabelText('Part type')
    fireEvent.focus(type)
    field('Part type', 'bike.chain')
    fireEvent.keyDown(type, { key: 'ArrowDown' })
    fireEvent.keyDown(type, { key: 'Enter' })
    expect(screen.getByLabelText('Position')).toHaveValue('chain')
    field('Start', '2026-03-10')
    fireEvent.change(screen.getByRole('combobox', { name: 'Part type applies from' }), { target: { value: 'date' } })
    const since = screen.getAllByLabelText('Part type applies from').at(-1) as HTMLInputElement
    fireEvent.change(since, { target: { value: '2026-03-12' } })
    expect(screen.getByRole('status')).toHaveTextContent('at the latest')
    expect(submit().disabled).toBe(true)
    fireEvent.change(since, { target: { value: '2026-03-01' } })
    fireEvent.click(submit())
    expect(sent()).toMatchObject([
      { kind: 'retype', at: '2026-02-28T23:00:00.000Z', data: { typeKey: 'bike.chain' } },
      { kind: 'mounting', at: '2026-03-09T23:00:00.000Z' },
    ])
  })

  it('corrects both limits of a recorded mounting, with the swap or leaving a gap', () => {
    show(chain, {
      partId: 'chain',
      gearId: 'bike',
      slot: 'chain',
      start: '2026-02-01T10:30:00Z',
      end: '2026-03-01T10:30:00Z',
    })
    expect(submit().disabled).toBe(true)
    field('End', '2026-01-01')
    expect(screen.getByRole('status')).toHaveTextContent('The end must be after the start.')
    field('End', '2026-02-20')
    fireEvent.click(screen.getByRole('radio', { name: /Change only this part/ }))
    fireEvent.click(submit())
    expect(sent()).toEqual([
      {
        kind: 'mounting',
        at: '2026-02-01T10:30:00Z',
        target: chain.target,
        data: {
          mounting: {
            start: '2026-02-01T10:30:00Z',
            gearId: 'bike',
            slot: 'chain',
            until: '2026-02-20T10:30:00.000Z',
            separate: true,
          },
        },
      },
    ])
  })

  it('offers assemblies that have a position for the part', () => {
    show({ ...chain, typeKey: 'bike.tire' })
    const holder = screen.getByLabelText('Equipment or assembly') as HTMLSelectElement
    const assemblies = within(holder).getByRole('group', { name: 'Assemblies' })
    expect(
      within(assemblies)
        .getAllByRole('option')
        .map(option => option.textContent),
    ).toEqual(['Wheel #2'])
    fireEvent.change(holder, { target: { value: 'part:wheel' } })
    field('Start', '2026-03-10')
    fireEvent.click(submit())
    expect(sent()[0].data.mounting).toMatchObject({ parentId: 'wheel' })
    expect(sent()[0].data.mounting).not.toHaveProperty('gearId')
  })
})

describe('StartEditor', () => {
  it('suggests the earliest use and previews type, status and chosen parts together', () => {
    hooks.records.mockReturnValue(records({ evidence: [{ startedAt: '2026-03-01T08:00:00Z' }] as never }))
    const mounted = { state: 'mounted', free: false, active: true, reminders: true, gearId: 'bike' } as const
    const saddle = workshopRow('part', 'saddle', 'Saddle', {
      typeKey: 'bike.saddle',
      today: { ...mounted, slot: 'saddle', directSince: '2026-04-01T08:00:00Z' },
    })
    const early = workshopRow('part', 'early', 'Early part', {
      today: { ...mounted, directSince: '2026-01-01T08:00:00Z' },
    })
    const untyped = workshopRow('part', 'crank', 'Crank', { review: 'pending_review', today: unclear })
    render(
      <StartEditor
        gear={bike}
        zone="Europe/Berlin"
        inventory={[bike, other, chain, saddle, early, untyped]}
        onClose={onClose}
        onReview={onReview}
      />,
    )
    expect(hooks.records).toHaveBeenCalledWith({ view: 'equipment', gear: 'bike', section: 'evidence', limit: 1 })
    expect(screen.getByLabelText('Start')).toHaveValue('2026-03-01')
    expect(screen.getByText('1 more part needs a part type first.')).toBeInTheDocument()
    // A part recorded from before the start needs nothing.
    expect(screen.queryByText('Early part')).toBeNull()
    field('Equipment type', 'bike.gravel')
    fireEvent.click(screen.getByRole('checkbox', { name: 'Select all with a known position' }))
    fireEvent.click(submit())
    const at = '2026-02-28T23:00:00.000Z'
    expect(sent()).toEqual([
      { kind: 'retype', at, target: bike.target, data: { typeKey: 'bike.gravel' } },
      { kind: 'status', at, target: bike.target, data: { state: 'active' } },
      { kind: 'mounting', at, target: chain.target, data: { mounting: { gearId: 'bike', slot: 'chain' } } },
      {
        kind: 'mounting',
        at,
        target: saddle.target,
        data: { mounting: { start: '2026-04-01T08:00:00Z', gearId: 'bike', slot: 'saddle' } },
      },
    ])
  })
})
