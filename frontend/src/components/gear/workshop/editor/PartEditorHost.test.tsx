import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopChange, WorkshopCounter, WorkshopRow } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { gearSchema } from '@/lib/generatedGearSchema'
import { PartEditorHost, type PartEditorHostProps, partPayer } from './PartEditorHost'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
  useCurrentUserId: () => 'owner',
  useAccountCurrency: () => undefined,
}))
vi.mock('@/lib/auth', () => ({ isAuthenticated: () => false, apiFetch: vi.fn() }))
vi.mock('@/api/workshop', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/workshop')>()),
  useWorkshop: () => ({ data: undefined }),
}))
vi.mock('../../useDocuments', async importOriginal => ({
  ...(await importOriginal<typeof import('../../useDocuments')>()),
  useGearDocuments: () => ({ data: [] }),
}))

const at = '2026-03-19T13:00:00Z'
const location = { state: 'mounted' as const, free: false, active: true, reminders: true }
function item(id: string, typeKey: string, kind = 'part'): WorkshopRow {
  const target = { kind, id }
  const where = { ...location, gearId: kind === 'gear' ? undefined : 'bike' }
  return {
    target,
    name: id,
    typeKey,
    at: where,
    today: where,
    review: 'none',
    lifetime: {},
    totals: {},
    identity: { name: id, typeKey, definition: { target, typeKey } },
  }
}

function show(onReview = vi.fn(), props: Partial<PartEditorHostProps> = {}) {
  const bike = item('bike', 'bike', 'gear')
  const wheel = item('wheel', 'bike.wheel')
  const sealant = item('sealant', 'bike.tubeless_sealant')
  sealant.at = { ...sealant.at, parentId: 'wheel', slot: 'sealant' }
  sealant.today = sealant.at
  const client = new QueryClient()
  client.setQueryData(['gear-schema', 0], { schema: gearSchema, etag: 'w1' })
  render(
    <QueryClientProvider client={client}>
      <PartEditorHost
        intent="work"
        row={sealant}
        gearId="bike"
        inventory={[wheel, sealant]}
        equipment={[bike]}
        at={at}
        zone="UTC"
        renderTime={() => null}
        onCancel={vi.fn()}
        onReview={onReview}
        {...props}
      />
    </QueryClientProvider>,
  )
  return onReview
}
const change = (name: string | RegExp, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } })
const submit = () => fireEvent.click(screen.getByRole('button', { name: 'Review changes' }))

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

const task = {
  id: 'task',
  name: 'Top up sealant',
  start: '2026-01-01T00:00:00Z',
  zone: 'UTC',
  conditions: [{ metric: 'calendar_months', limit: 3 }],
}
const isSealant = (identity: unknown) => (identity as { typeKey: string }).typeKey === 'bike.tubeless_sealant'

describe('PartEditorHost', () => {
  it('confirms a refill together with its cost in one request', async () => {
    const review = show()
    change('Volume', '30')
    fireEvent.click(screen.getByRole('radio', { name: 'Enter an amount' }))
    change(/^Costs count towards$/, 'bike')
    fireEvent.change(screen.getByRole('textbox', { name: /^Amount/ }), { target: { value: '12.50' } })
    change(/^Currency/, 'EUR')
    fireEvent.blur(screen.getByLabelText(/^Currency/))
    await waitFor(() => {
      submit()
      expect(review).toHaveBeenCalledOnce()
    })
    expect(review.mock.calls[0][0]).toMatchObject([
      { kind: 'work', data: { actions: [{ kind: 'refill', volume: 30 }] } },
      {
        kind: 'cost',
        target: { kind: 'part', id: 'sealant' },
        at,
        data: { cost: { posting: { kind: 'purchase', state: 'booked', currency: 'EUR', payerGearId: 'bike' } } },
      },
    ])
  })

  it('holds back an incomplete cost instead of dropping it', () => {
    const review = show()
    change('Volume', '30')
    fireEvent.click(screen.getByRole('radio', { name: 'Enter an amount' }))
    submit()
    expect(review).not.toHaveBeenCalled()
    change(/^Costs count towards$/, 'bike')
    fireEvent.change(screen.getByRole('textbox', { name: /^Amount/ }), { target: { value: 'twelve' } })
    change(/^Currency/, 'EUR')
    fireEvent.blur(screen.getByLabelText(/^Currency/))
    submit()
    expect(review).not.toHaveBeenCalled()
    const alerts = screen.getAllByRole('alert').map(alert => alert.textContent)
    expect(alerts).toEqual(['Enter an amount such as 12.50.'])
  })
})

describe('partPayer', () => {
  const gear = item('bike', 'bike', 'gear')
  const away = { ...location, state: 'stored' as const }
  const stored = { ...item('wheel', 'bike.wheel'), at: away, today: away }
  it.each([
    ['takes over the intervals of a fill renewed with its assembly', [task], [['Top up sealant', 3]]],
    ['suggests the rules of its type where nothing recurs', [{ ...task, oneOff: true }], [['Check level', 90]]],
    [
      'prefers a recorded interval to the suggestion of the same rule',
      [{ ...task, key: 'check_level', conditions: [{ metric: 'elapsed_days', limit: 60 }] }],
      [['Top up sealant', 60]],
    ],
  ])('%s', (_, definitions, expected) => {
    const layout = gearSchema.templates?.find(template => template.key === 'bike.wheel')
    const on = (id: string, typeKey: string): WorkshopRow => {
      const row = item(id, typeKey)
      const at = { ...row.at, parentId: 'wheel', slot: typeKey.replace('bike.', '').replace('tubeless_', '') }
      return { ...row, at, today: at }
    }
    const wheel = item('wheel', 'bike.wheel')
    wheel.identity = { ...wheel.identity, definition: { ...wheel.identity?.definition, template: layout } } as never
    const tape = on('tape', 'bike.rim_tape')
    const sealant = { ...on('sealant', 'bike.tubeless_sealant'), care: { definitions } } as WorkshopRow
    const inventory = [wheel, tape, on('tire', 'bike.tire'), sealant]
    const review = show(undefined, { intent: 'swap', row: tape, inventory })
    change('sealant', 'renew')
    change('Volume', '90')
    fireEvent.click(screen.getByRole('checkbox', { name: 'Everything is put back together after this work.' }))
    fireEvent.change(screen.getByRole('textbox', { name: 'Name' }), { target: { value: 'New tape' } })
    submit()
    const changes = review.mock.calls[0][0] as WorkshopChange[]
    const fill = changes.find(({ kind, data }) => kind === 'create' && data.identity && isSealant(data.identity))
    const tasks = changes.filter(({ kind, target }) => kind === 'service' && target.localRef === fill?.target.localRef)
    expect(fill).toBeDefined()
    const rules = tasks.map(({ data }) => (data.service as { task: typeof task }).task)
    expect(rules.map(rule => [rule.name, rule.conditions[0].limit])).toEqual(expected)
  })

  it('charges the equipment a part goes to or sits on, a new part without equipment to the stock', () => {
    expect(partPayer({ isNew: true, parent: gear })).toBe('bike')
    expect(partPayer({ isNew: true, parent: item('wheel', 'bike.wheel') })).toBe('bike')
    expect(partPayer({ isNew: false, source: item('chain', 'bike.chain') })).toBe('bike')
    expect(partPayer({ isNew: true })).toBe(':stock')
    expect(partPayer({ isNew: true, parent: stored }, 'page-bike')).toBe(':stock')
    expect(partPayer({ isNew: false, source: stored }, 'page-bike')).toBe('page-bike')
    // Earlier work belongs to the equipment the part sat on then.
    expect(partPayer({ isNew: false, source: { ...item('wheel', 'bike.wheel'), today: away } })).toBe('bike')
  })

  it('shows the taken-over usage of a part with its date next to the field that changes it', () => {
    const chain = item('chain', 'bike.chain')
    const opening = {
      target: chain.target,
      at: '2026-02-01T00:00:00Z',
      value: 800_000,
      estimated: false,
      source: 'legacy',
    }
    chain.lifetime = { distance_m: { value: 900_000, opening } as WorkshopCounter }
    show(vi.fn(), { intent: 'edit', row: chain, inventory: [chain] })
    fireEvent.click(screen.getByText('Previous usage'))
    const note = screen.getByText(/^Previous balance 800\.0\skm/)
    expect(note).toHaveTextContent('2026')
    expect(note.closest('div')).toContainElement(screen.getByRole('textbox', { name: 'Distance (km)' }))
  })

  it('shows the equipment type a part is limited to and lets it be cleared', async () => {
    const chain = item('chain', 'bike.chain')
    chain.identity = { ...chain.identity!, presetGearTypeKey: 'bike.gravel' }
    const review = show(vi.fn(), { intent: 'edit', row: chain, inventory: [chain] })
    const preset = screen.getByRole('combobox', { name: 'Gear type preset' })
    expect(preset).toHaveValue('Gravel bike')
    fireEvent.focus(preset)
    const names = screen.getAllByRole('option').map(option => option.textContent)
    expect(names[0]).toBe('No preset')
    expect(names.length).toBeGreaterThan(5)
    // Types of the same name are told apart, and a chain goes on no shoe.
    expect(new Set(names).size).toBe(names.length)
    expect(names.join()).not.toMatch(/shoe/i)
    fireEvent.click(screen.getByRole('option', { name: 'No preset' }))
    await waitFor(() => {
      submit()
      expect(review).toHaveBeenCalled()
    })
    const identity = review.mock.calls[0][0][0].data.identity
    expect(identity.typeKey).toBe('bike.chain')
    expect(identity.presetGearTypeKey).toBeUndefined()
  })

  it('names a limiting type the account has deleted and lets it be cleared', () => {
    const chain = item('chain', 'bike.chain')
    chain.identity = { ...chain.identity!, presetGearTypeKey: 'custom.cargo' }
    show(vi.fn(), { intent: 'edit', row: chain, inventory: [chain] })
    const preset = screen.getByRole('combobox', { name: 'Gear type preset' })
    expect(preset).toHaveValue('custom.cargo')
    fireEvent.focus(preset)
    fireEvent.click(screen.getByRole('option', { name: 'No preset' }))
    expect(preset).toHaveValue('No preset')
  })
})

describe('Bike mounting review', () => {
  it('lets the user select an occupied shifter side without silently picking the other one or ejecting a part', () => {
    const bike = item('bike', 'bike', 'gear')
    bike.bikeSlots = ['left', 'right'].map(side => ({
      key: 'shift_lever_' + side,
      componentType: 'bike.shift_lever',
      labels: { de: side === 'left' ? 'Links' : 'Rechts', en: side },
    }))
    const old = item('incumbent', 'bike.shift_lever')
    old.at = { ...old.at, slot: 'shift_lever_right', bikePosition: 'shift_lever_right' }
    const next = item('incoming', 'bike.trigger')
    next.at = { ...next.at, gearId: undefined, state: 'stored', free: true }
    const review = show(vi.fn(), { intent: 'transfer', row: next, inventory: [old, next], equipment: [bike] })
    const slot = screen.getByRole('combobox', { name: 'Position' })
    expect(slot).toHaveValue('')
    submit()
    expect(review).not.toHaveBeenCalled()
    expect(screen.getByRole('option', { name: /incumbent/ })).toBeEnabled()
    fireEvent.change(slot, { target: { value: 'shift_lever_right' } })
    submit()
    expect(review.mock.calls[0][0][0].data.moves).toEqual([
      { partId: 'incoming', gearId: 'bike', slot: 'shift_lever_right', bikePosition: 'shift_lever_right' },
    ])
  })

  it('sends the chosen side separately from the local name when replacing an unresolved shifter', () => {
    const bike = item('bike', 'bike', 'gear')
    bike.identity!.definition.template = {
      key: 'personal.layout',
      gearType: 'bike',
      labels: { de: 'Anordnung', en: 'Layout' },
      slots: [
        {
          key: 'control',
          componentType: 'bike.trigger',
          multiple: true,
          labels: { de: 'Bedienelement', en: 'Control' },
        },
      ],
    }
    const old = item('pair', 'bike.trigger')
    old.at = { ...old.at, slot: 'control' }
    const next = item('incoming', 'bike.trigger')
    next.at = { ...next.at, gearId: undefined, state: 'stored', free: true }
    const review = show(vi.fn(), {
      intent: 'swap',
      row: old,
      initialReplacement: 'incoming',
      inventory: [old, next],
      equipment: [bike],
    })
    submit()
    expect(review).not.toHaveBeenCalled()
    change('Mounting side', 'shift_lever_right')
    submit()
    expect(review.mock.calls[0][0][0].data.moves).toEqual([
      { partId: 'incoming', gearId: 'bike', slot: 'control', bikePosition: 'shift_lever_right' },
    ])
  })
})
