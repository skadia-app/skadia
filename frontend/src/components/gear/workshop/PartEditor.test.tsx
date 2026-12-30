import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearSchema, remoteSides } from '@/lib/generatedGearSchema'
import { PartEditor, type PartEditorProps } from './PartEditor'
import type { WorkshopRow } from '@/api/workshop'
import { initialDraft, planPart } from './editor/plan'
import { Replacement } from './editor/Replacement'
import { handlebarRemoteType, remoteFunctionsKey } from './editor/remoteValues'

beforeEach(async () => {
  await i18n.changeLanguage('en')
})
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ units: 'imperial', locale: 'en' }) }))
function show(props: Partial<PartEditorProps> = {}, schema?: EffectiveGearSchema) {
  const review = vi.fn()
  const client = new QueryClient()
  if (schema) client.setQueryData(['gear-schema', 0], { schema, etag: 'w1' })
  const view = (pending = false, more: Partial<PartEditorProps> = {}) => (
    <QueryClientProvider client={client}>
      <PartEditor
        at="2026-03-19T13:00:00Z"
        pending={pending}
        intent="create"
        equipment={[]}
        inventory={[]}
        onCancel={vi.fn()}
        onReview={review}
        renderTime={() => null}
        {...props}
        {...more}
      />
    </QueryClientProvider>
  )
  const { rerender } = render(view(), { wrapper: MemoryRouter })
  return { review, view, rerender }
}
const set = (name: string, value: string) => fireEvent.change(screen.getByLabelText(name), { target: { value } })
const submit = () => fireEvent.click(screen.getByRole('button', { name: 'Review changes' }))
function type(label: string) {
  const input = screen.getByRole('combobox', { name: 'Type' })
  fireEvent.focus(input)
  fireEvent.change(input, { target: { value: label } })
  fireEvent.click(screen.getByRole('option', { name: new RegExp(label, 'i') }))
}
const at = { state: 'stored' as const, free: true, active: false, reminders: true }
const target = { id: 'a', kind: 'part' }
const part: WorkshopRow = {
  name: 'Spare',
  typeKey: 'bike.spoke',
  review: 'none',
  target,
  at,
  today: at,
  totals: {},
  lifetime: {},
  identity: {
    typeKey: 'bike.spoke',
    name: 'Spare',
    condition: 'used',
    serialNumber: '123',
    freeFields: [{ key: 'alloy', label: 'Custom alloy', value: 'A' }],
    attributes: { quantity: 32 },
    definition: { typeKey: 'bike.spoke', target },
  },
}
describe('PartEditor', () => {
  it('labels the fields of the type like every other field', () => {
    show()
    type('Pedals')
    const style = (name: string | RegExp) => {
      const label = screen.getByText(name, { selector: 'label, label *' })
      const styled = [
        label,
        ...(label.closest('label') ? [label.closest('label')!, label.closest('label')!.parentElement!] : []),
      ]
      return ['text-sm', 'text-xs', 'font-medium', 'text-neutral-600'].filter(name =>
        styled.some(element => element.classList.contains(name)),
      )
    }
    for (const name of ['Name', 'Brand', 'EAN/GTIN', 'Pedal type', 'Purchase date', 'Distance (mi)'])
      expect([name, style(name)]).toEqual([name, ['text-sm', 'font-medium']])
  })

  it('uses the catalog aliases and keeps entered values after review, including zero and converted imperial units', () => {
    const { review, view, rerender } = show()
    const tape = gearSchema.componentTypes?.find(t => t.key === 'bike.rim_tape')
    type(tape?.workshop?.synonyms?.[0]?.en ?? 'Rim tape')
    set('Name', 'Road')
    set('Condition at purchase', 'used')
    set('Distance (mi)', '5')
    set('Activities', '0')
    submit()
    expect(review).toHaveBeenCalledOnce()
    expect(review.mock.calls[0][0]).toMatchObject([
      {
        kind: 'create',
        target: { localRef: 'newPart' },
        data: { identity: { name: 'Road', condition: 'used', typeKey: 'bike.rim_tape' } },
      },
      { kind: 'opening', data: { balances: { distance_m: 8046.72, activity_count: 0 } } },
    ])
    rerender(view(true))
    rerender(view())
    expect(screen.getByLabelText('Name')).toHaveProperty('value', 'Road')
  })
  it('replaces a carried opening balance but leaves a recorded one to the history', () => {
    const opening = (source: string) =>
      ({ distance_m: { opening: { at: '2026-01-01T00:00:00Z', value: 1609.344, source } } }) as WorkshopRow['lifetime']
    const edit = (source: string) =>
      show({ intent: 'edit', row: { ...part, lifetime: opening(source) }, inventory: [part] })
    edit('legacy')
    expect(screen.getByLabelText('Distance (mi)')).toBeInTheDocument()
    cleanup()
    edit('manual')
    expect(screen.queryByLabelText('Distance (mi)')).toBeNull()
    expect(screen.getByLabelText('Activities')).toBeInTheDocument()
    expect(screen.getByText(/history/)).toBeInTheDocument()
  })
  it('reopens the failing section and keeps unrelated metadata during edit', () => {
    const { review } = show({ intent: 'edit', row: part, inventory: [part] })
    set('Field name', '')
    submit()
    expect(review).not.toHaveBeenCalled()
    expect(screen.getByLabelText('Field name').closest('details')?.open).toBe(true)
    expect(document.activeElement).toBe(screen.getByLabelText('Field name'))
    set('Field name', 'Alloy')
    set('Brand', 'Model works')
    submit()
    const identity = review.mock.calls[0][0][0].data.identity
    expect(identity).toMatchObject({
      name: 'Spare',
      brand: 'Model works',
      serialNumber: '123',
      attributes: { quantity: 32 },
      freeFields: [{ key: 'alloy', label: 'Alloy', value: 'A' }],
    })
    expect(identity).not.toHaveProperty('definition')
  })
  it('reads a number of an own field in the notation of the language', () => {
    const field = { key: 'gap', label: 'Gap', value: 1.5 }
    const measured = { ...part, identity: { ...part.identity!, freeFields: [field] } }
    const { review } = show({ intent: 'edit', row: measured, inventory: [measured] })
    set('Value', 'wide')
    submit()
    expect(review).not.toHaveBeenCalled()
    set('Value', '-2,25')
    submit()
    expect(review.mock.calls[0][0][0].data.identity.freeFields).toEqual([{ ...field, value: -2.25 }])
  })
  it('records trade item numbers and links of a part and keeps them through a type change', () => {
    const linked = { ...part, identity: { ...part.identity!, links: [{ url: 'https://shop.example/spokes' }] } }
    const { review } = show({ intent: 'edit', row: linked, inventory: [linked] })
    set('EAN/GTIN', '4006381333931')
    set('Manufacturer part number', 'SP-2.0')
    expect(screen.getByLabelText('Address')).toHaveProperty('value', 'https://shop.example/spokes')
    submit()
    expect(review.mock.calls[0][0][0].data.identity).toMatchObject({
      attributes: { quantity: 32, gtin: '4006381333931', manufacturer_part_number: 'SP-2.0' },
      links: [{ url: 'https://shop.example/spokes' }],
    })
  })
  it('names the purchase date in the language of the user in the collapsed summary', () => {
    const bought = { ...part, identity: { ...part.identity!, purchasedAt: '2026-08-21' } }
    show({ intent: 'edit', row: bought, inventory: [bought] })
    const summary = screen.getByText('Purchase and condition').nextElementSibling
    expect(summary?.textContent).toBe('Used · Aug 21, 2026')
  })
  it('does not submit a trade item number with a wrong check digit', () => {
    const { review } = show({ intent: 'edit', row: part, inventory: [part] })
    set('EAN/GTIN', '4006381333932')
    submit()
    expect(review).not.toHaveBeenCalled()
    expect(screen.getByLabelText('EAN/GTIN').closest('details')?.open).toBe(true)
  })
  it('gives up the defaults of the former type and asks only about entered values', () => {
    const defaults = {
      'bike.spacer': { quantity: 4, dimensions: '10 mm' },
      'bike.thru_axle': { dimensions: '12 mm' },
    }
    const { review } = show({}, { ...gearSchema, componentAttributeDefaults: defaults })
    type('Spacer')
    set('Name', 'Axle')
    type('Thru axle')
    expect(screen.queryByRole('dialog')).toBeNull()
    submit()
    expect(review.mock.calls[0][0][0].data.identity).toMatchObject({
      typeKey: 'bike.thru_axle',
      attributes: { dimensions: '12 mm' },
    })
    type('Spacer')
    set('Quantity', '6')
    type('Thru axle')
    expect(screen.getByRole('dialog')).toHaveTextContent('Quantity')
    expect(screen.getByRole('dialog')).not.toHaveTextContent('Dimensions')
  })
  it('keeps entered values until the new type is confirmed', () => {
    const { review } = show({ intent: 'edit', row: part, inventory: [part] })
    type('Rim tape')
    fireEvent.click(screen.getAllByRole('button', { name: 'Cancel' }).at(-1)!)
    submit()
    expect(review.mock.calls[0][0][0].data.identity).toMatchObject({
      typeKey: 'bike.spoke',
      attributes: { quantity: 32 },
    })
  })
})

describe('Handlebar remote functions', () => {
  const remote = (id: string, values: string[], location: WorkshopRow['at'] = at): WorkshopRow => {
    const target = { kind: 'part', id }
    const attributes = { [remoteFunctionsKey]: values }
    return {
      name: id,
      typeKey: handlebarRemoteType,
      attributes,
      review: 'none',
      target,
      at: location,
      today: location,
      totals: {},
      lifetime: {},
      identity: {
        name: id,
        typeKey: handlebarRemoteType,
        attributes,
        definition: { typeKey: handlebarRemoteType, target },
      },
    }
  }
  const bike: WorkshopRow = {
    name: 'Bike',
    typeKey: 'bike',
    review: 'none',
    target: { kind: 'gear', id: 'bike' },
    at: { ...at, state: 'active', free: false },
    today: { ...at, state: 'active', free: false },
    totals: {},
    lifetime: {},
    bikeSlots: Object.values(remoteSides).map(key => ({ key, componentType: handlebarRemoteType, multiple: true })),
  }
  const seatpost = () => screen.getByRole('checkbox', { name: 'Seatpost' })
  const fork = () => screen.getByRole('checkbox', { name: 'Suspension fork' })
  const shock = () => screen.getByRole('checkbox', { name: 'Rear shock' })
  function chooseAlias(alias: 'Dropper lever' | 'Lockout lever') {
    const input = screen.getByRole('combobox', { name: 'Type' })
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: alias } })
    fireEvent.click(screen.getByRole('option', { name: new RegExp(`^${alias}`) }))
  }

  it('finds both aliases and keeps manual functions, including an explicit empty selection', () => {
    const { review } = show()
    chooseAlias('Dropper lever')
    expect(seatpost()).toBeChecked()
    expect(fork()).not.toBeChecked()
    expect(screen.getByRole('group', { name: 'Functions' }).closest('details')).toBeNull()
    chooseAlias('Lockout lever')
    expect(seatpost()).not.toBeChecked()
    expect(fork()).not.toBeChecked()
    expect(shock()).not.toBeChecked()
    fireEvent.click(fork())
    fireEvent.click(shock())
    chooseAlias('Dropper lever')
    expect(seatpost()).not.toBeChecked()
    set('Name', 'Twin lever')
    submit()
    expect(review.mock.lastCall?.[0]).toMatchObject([
      {
        kind: 'create',
        data: { identity: { typeKey: handlebarRemoteType, attributes: { [remoteFunctionsKey]: ['fork', 'shock'] } } },
      },
    ])
    fireEvent.click(fork())
    fireEvent.click(shock())
    chooseAlias('Dropper lever')
    submit()
    expect(review.mock.lastCall?.[0][0].data.identity.attributes).toEqual({ [remoteFunctionsKey]: [] })
  })

  it('finds personal aliases without using their order for a function suggestion', () => {
    const componentTypes = gearSchema.componentTypes?.map(item =>
      item.key === handlebarRemoteType && item.workshop
        ? { ...item, workshop: { ...item.workshop, synonyms: [{ de: 'Kombihebel', en: 'Twin lever' }] } }
        : item,
    )
    const { review } = show(
      {},
      {
        ...gearSchema,
        componentTypes,
        componentAttributeDefaults: { [handlebarRemoteType]: { [remoteFunctionsKey]: ['fork'] } },
      },
    )
    const input = screen.getByRole('combobox', { name: 'Type' })
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: 'Twin lever' } })
    expect(screen.getByRole('option', { name: /^Handlebar remote/ })).toBeVisible()
    chooseAlias('Lockout lever')
    expect(fork()).not.toBeChecked()
    expect(seatpost()).not.toBeChecked()
    set('Name', 'Twin lever')
    submit()
    expect(review.mock.lastCall?.[0][0].data.identity.attributes).toEqual({ [remoteFunctionsKey]: [] })
    chooseAlias('Dropper lever')
    expect(seatpost()).toBeChecked()
  })

  it('reloads the dated identity for editing and records functions without a move', () => {
    const today = remote('Twin lever', ['fork'])
    const earlier = remote('Twin lever', ['fork', 'shock'])
    const { review, view, rerender } = show({ intent: 'edit', row: today, inventory: [today] })
    const pastAt = '2026-03-10T12:00:00Z'
    rerender(view(false, { row: earlier, inventory: [earlier], at: pastAt, pastAt }))
    submit()
    expect(review).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Discard edits and load details for this time' }))
    expect(shock()).toBeChecked()
    fireEvent.click(shock())
    submit()
    expect(review.mock.lastCall?.[0]).toMatchObject([
      {
        kind: 'edit',
        at: pastAt,
        target: earlier.target,
        data: { identity: { attributes: { [remoteFunctionsKey]: ['fork'] } } },
      },
    ])
  })

  it('uses the dated incoming part on installation and allows clearing all functions with the move', () => {
    const today = remote('Twin lever', ['fork'])
    const earlier = remote('Twin lever', ['shock'])
    const { review, view, rerender } = show({
      intent: 'transfer',
      row: today,
      inventory: [today],
      equipment: [bike],
      initialParent: 'gear:bike',
      initialSlot: remoteSides.left,
    })
    expect(fork()).toBeChecked()
    fireEvent.click(seatpost())
    const pastAt = '2026-03-10T12:00:00Z'
    rerender(view(false, { inventory: [earlier], at: pastAt, pastAt }))
    expect(seatpost()).not.toBeChecked()
    expect(shock()).toBeChecked()
    submit()
    expect(review.mock.lastCall?.[0]).toMatchObject([
      {
        kind: 'move',
        at: pastAt,
        target: today.target,
        data: { moves: [{ partId: today.target.id }] },
      },
    ])
    expect(review.mock.lastCall?.[0][0].data.moves[0]).not.toHaveProperty('remoteFunctions')
    fireEvent.click(shock())
    submit()
    expect(review.mock.lastCall?.[0][0].data.moves[0].remoteFunctions).toEqual([])
  })

  it('uses the selected replacement and sends the functions on its movement only', () => {
    const old = remote('Old lever', ['seatpost'], {
      ...at,
      state: 'mounted',
      active: true,
      free: false,
      gearId: 'bike',
      slot: remoteSides.left,
      bikePosition: remoteSides.left,
    })
    const first = remote('First spare', ['fork', 'shock'])
    const second = remote('Second spare', ['other'])
    const { review } = show({
      intent: 'swap',
      row: old,
      inventory: [old, first, second],
      equipment: [bike],
      initialReplacement: first.target.id,
    })
    expect(fork()).toBeChecked()
    expect(shock()).toBeChecked()
    expect(seatpost()).not.toBeChecked()
    fireEvent.click(shock())
    set('Replacement part', second.target.id)
    expect(fork()).not.toBeChecked()
    expect(screen.getByRole('checkbox', { name: 'Other' })).toBeChecked()
    fireEvent.click(fork())
    submit()
    expect(review.mock.lastCall?.[0]).toMatchObject([
      {
        kind: 'move',
        target: second.target,
        data: { moves: [{ partId: old.target.id }, { partId: second.target.id, remoteFunctions: ['other', 'fork'] }] },
      },
    ])
    expect(review.mock.lastCall?.[0][0].data.moves[0]).not.toHaveProperty('remoteFunctions')
  })
})

it('suggests the catalog positions of equipment without a template and keeps a free name', () => {
  const where = { state: 'active' as const, free: false, active: true, reminders: true }
  const bike: WorkshopRow = {
    name: 'Commuter',
    typeKey: 'bike',
    review: 'none',
    target: { kind: 'gear', id: 'commuter' },
    at: where,
    today: where,
    totals: {},
    lifetime: {},
    identity: {
      name: 'Commuter',
      typeKey: 'bike',
      definition: { typeKey: 'bike', target: { kind: 'gear', id: 'commuter' } },
    },
  }
  show({ equipment: [bike], gearId: 'commuter', initialTypeKey: 'bike.tire' })
  const position = screen.getByRole('combobox', { name: 'Position (optional)' })
  const options = [...position.querySelectorAll('option')].map(option => option.textContent)
  expect(options[0]).toBe('No position')
  expect(options.at(-1)).toBe('Other position …')
  expect(options).toHaveLength(4)
  expect(screen.queryByRole('textbox', { name: 'Position name' })).toBeNull()
  fireEvent.change(position, { target: { value: '\u0000other' } })
  fireEvent.change(screen.getByRole('textbox', { name: 'Position name' }), { target: { value: 'Trailer' } })
  expect(screen.getByRole('textbox', { name: 'Position name' })).toHaveValue('Trailer')
  cleanup()

  // A part of a wheel gets the positions of both wheels rather than a field for a name.
  show({ equipment: [bike], gearId: 'commuter', initialTypeKey: 'bike.brake_rotor' })
  const rotor = screen.getByRole('combobox', { name: 'Position (optional)' })
  expect([...rotor.querySelectorAll('option')].slice(1, -1).map(option => option.textContent)).toEqual([
    'Brake rotor, front',
    'Brake rotor, rear',
  ])
})

describe('Replacing a part taken over without a position', () => {
  const placed = (id: string, location: Partial<WorkshopRow['at']>): WorkshopRow => {
    const here = { state: 'mounted' as const, active: true, free: false, reminders: true, ...location }
    const kind = id === 'bike' ? 'gear' : 'part'
    const typeKey = id === 'bike' ? 'bike' : 'bike.brake'
    return {
      name: id,
      typeKey,
      review: 'none',
      target: { kind, id },
      at: here,
      today: here,
      totals: {},
      lifetime: {},
      identity: {
        typeKey,
        name: id,
        definition: { typeKey, target: { kind, id }, template: gearSchema.templates?.find(t => t.key === typeKey) },
      },
    }
  }
  const bike = placed('bike', { state: 'active' })
  const brakeA = placed('brakeA', { gearId: 'bike' })
  const brakeB = placed('brakeB', { gearId: 'bike' })
  const spare = placed('spareBrake', { state: 'stored', free: true, active: false })

  it('asks for the position when several fit and moves the replacement there', () => {
    const { review } = show({ intent: 'swap', row: brakeA, equipment: [bike], inventory: [brakeA, brakeB, spare] })
    const slotSelect = () =>
      screen.queryAllByLabelText('Position').find((e): e is HTMLSelectElement => e instanceof HTMLSelectElement)
    set('Replacement part', 'spareBrake')
    const position = slotSelect()
    if (!position) throw new Error('no position select')
    expect([...position.options].filter(o => !o.disabled).map(o => o.value)).toEqual(['brake_front', 'brake_rear'])
    submit()
    expect(review).not.toHaveBeenCalled()
    expect(document.activeElement).toBe(position)
    fireEvent.change(position, { target: { value: 'brake_rear' } })
    set('Where should brakeA go?', 'retire')
    expect(position.value).toBe('brake_rear')
    submit()
    expect(review).toHaveBeenCalledOnce()
    const move = review.mock.calls[0][0].find((c: { kind: string }) => c.kind === 'move')
    expect(move.data.moves).toContainEqual({ partId: 'spareBrake', gearId: 'bike', slot: 'brake_rear' })
  })

  describe('when other parts hold the positions', () => {
    const front = placed('frontBrake', { gearId: 'bike', slot: 'brake_front' })
    const rear = placed('rearBrake', { gearId: 'bike', slot: 'brake_rear' })
    const choices = (label: string) =>
      [...screen.getByLabelText<HTMLSelectElement>(label).options].slice(1).map(o => [o.text, o.disabled])

    it('names them and goes on with one of them instead of asking for a position', () => {
      const onSwap = vi.fn()
      const inventory = [brakeA, front, rear, spare]
      const { review } = show({ intent: 'swap', row: brakeA, equipment: [bike], inventory, onSwap })
      set('Replacement part', 'spareBrake')
      expect(screen.queryByLabelText('Position')).toBeNull()
      expect(screen.getByText(/occupied by frontBrake/)).toBeInTheDocument()
      expect(screen.getByText(/occupied by rearBrake/)).toBeInTheDocument()
      submit()
      expect(review).not.toHaveBeenCalled()
      fireEvent.click(screen.getByRole('button', { name: 'Replace rearBrake with brakeA' }))
      expect(onSwap.mock.calls[0].map(row => row.name)).toEqual(['rearBrake', 'brakeA'])
      fireEvent.click(screen.getByRole('button', { name: 'Swap frontBrake' }))
      expect(onSwap.mock.calls[1][0].name).toBe('frontBrake')
      expect(onSwap.mock.calls[1][1]).toBeUndefined()
    })

    it('shows a taken position with the part there and does not offer it', () => {
      show({ intent: 'transfer', row: spare, equipment: [bike], inventory: [front, spare], initialParent: 'gear:bike' })
      expect(choices('Position')).toEqual([
        ['Front brake · occupied by frontBrake', true],
        ['Rear brake', false],
      ])
      expect(screen.getByLabelText('Position')).toHaveValue('brake_rear')
    })

    it('does the same where the old part goes, and for suggested names without a layout', () => {
      const plain = placed('plain', { state: 'active' })
      plain.target = { kind: 'gear', id: 'plain' }
      plain.typeKey = 'bike'
      plain.identity!.definition = { typeKey: 'bike', target: plain.target }
      const there = placed('thereBrake', { gearId: 'plain', slot: 'brake_front' })
      const inventory = [front, rear, there, spare]
      show({ intent: 'swap', row: front, equipment: [bike, plain], inventory })
      set('Replacement part', 'spareBrake')
      set('Where should frontBrake go?', 'transfer')
      set('Mount on', 'gear:bike')
      expect(choices('Position')).toEqual([
        ['Front brake · occupied by spareBrake', true],
        ['Rear brake · occupied by rearBrake', true],
      ])
      set('Mount on', 'gear:plain')
      expect(choices('Position (optional)').slice(0, 2)).toEqual([
        ['Front brake · occupied by thereBrake', true],
        ['Rear brake', false],
      ])
      // The only free position is chosen, whether the bike has a layout of its own or not.
      expect(screen.getByLabelText('Position (optional)')).toHaveValue('brake_rear')
    })
  })

  describe('offering mounted parts to exchange positions with', () => {
    const swap = () => show({ intent: 'swap', row: brakeA, equipment: [bike], inventory: [brakeA, brakeB, spare] })
    const group = () => screen.getByRole('button', { name: /Mounted – exchange positions/ })

    it('keeps them collapsed behind a counted row after the stock', () => {
      swap()
      const replacement = screen.getByLabelText('Replacement part')
      expect([...replacement.querySelectorAll('option')].map(o => o.value)).toEqual(['', 'spareBrake'])
      expect(group()).toHaveTextContent('Mounted – exchange positions (1)')
      expect(group()).toHaveAttribute('aria-expanded', 'false')
      expect(screen.queryByRole('radio')).toBeNull()
    })

    it('expands on click and selects a mounted part', () => {
      swap()
      fireEvent.click(group())
      expect(group()).toHaveAttribute('aria-expanded', 'true')
      fireEvent.click(screen.getByRole('radio', { name: /brakeB/ }))
      expect(screen.getByRole('radio', { name: /brakeB/ })).toBeChecked()
      expect(screen.getByLabelText('Replacement part')).toHaveValue('brakeB')
      expect(screen.getByLabelText('Where should brakeA go?')).toHaveValue('exchange')
      fireEvent.change(screen.getByLabelText('Replacement part'), { target: { value: 'spareBrake' } })
      expect(screen.getByRole('radio', { name: /brakeB/ })).not.toBeChecked()
    })

    it('starts expanded when a mounted part is already chosen', () => {
      const input = {
        at: '2026-03-19T13:00:00Z',
        intent: 'swap' as const,
        row: brakeA,
        equipment: [bike],
        inventory: [brakeA, brakeB, spare],
      }
      const draft = { ...initialDraft(gearSchema, input), replacement: 'brakeB', disposition: 'exchange' as const }
      render(
        <Replacement
          schema={gearSchema}
          plan={planPart(gearSchema, input, draft, 'metric')}
          draft={draft}
          update={vi.fn()}
          equipment={input.equipment}
          inventory={input.inventory}
        />,
      )
      expect(group()).toHaveAttribute('aria-expanded', 'true')
      expect(screen.getByRole('radio', { name: /brakeB/ })).toBeChecked()
      expect(screen.getByLabelText('Replacement part')).toHaveValue('brakeB')
    })
  })
})

it('starts a fill renewed with its assembly at the amount the old fill started with', () => {
  const place = (id: string, typeKey: string, location: Partial<WorkshopRow['at']>): WorkshopRow => {
    const where = { state: 'mounted' as const, active: true, free: false, reminders: true, ...location }
    const target = { kind: typeKey === 'bike' ? 'gear' : 'part', id }
    return {
      name: id,
      typeKey,
      review: 'none',
      target,
      at: where,
      today: where,
      totals: {},
      lifetime: {},
      identity: {
        typeKey,
        name: id,
        condition: 'new',
        attributes: {},
        definition: { target, typeKey, template: gearSchema.templates?.find(t => t.key === typeKey) },
      },
    }
  }
  const bike = place('bike', 'bike', { state: 'active' })
  const wheel = place('wheel', 'bike.wheel', { gearId: 'bike', slot: 'wheel_rear' })
  const tape = place('tape', 'bike.rim_tape', { gearId: 'bike', parentId: 'wheel', slot: 'rim_tape' })
  const tire = place('tire', 'bike.tire', { gearId: 'bike', parentId: 'wheel', slot: 'tire' })
  const sealant = {
    ...place('sealant', 'bike.tubeless_sealant', { gearId: 'bike', parentId: 'wheel', slot: 'sealant' }),
    fill: { initialMl: 90, refilledMl: 30 },
  }
  show({ intent: 'swap', row: tape, equipment: [bike], inventory: [wheel, tape, tire, sealant] })
  set('sealant', 'renew')
  expect(screen.getByLabelText('Volume')).toHaveProperty('value', '90')
})

it('shows how much is filled in before and after topping up, replacing and removing a fill', () => {
  const row = (
    id: string,
    typeKey: string,
    at: Partial<WorkshopRow['at']>,
    extra: Partial<WorkshopRow> = {},
  ): WorkshopRow => {
    const where = { state: 'mounted' as const, active: true, free: false, reminders: true, ...at }
    const target = { kind: 'part', id }
    return { name: id, typeKey, review: 'none', target, at: where, today: where, totals: {}, lifetime: {}, ...extra }
  }
  const wheel = row('wheel', 'bike.wheel', { gearId: 'bike', slot: 'wheel_rear' })
  const place = { gearId: 'bike', parentId: 'wheel', slot: 'sealant' }
  const sealant = row('sealant', 'bike.tubeless_sealant', place, { fill: { initialMl: 90, refilledMl: 30 } })
  const after = () => screen.getByText('Afterwards').nextSibling?.textContent
  show({ intent: 'work', row: sealant, equipment: [], inventory: [wheel, sealant] })
  expect(screen.getByText('Filled so far').nextSibling).toHaveTextContent('120 mL')
  expect(after()).toBe('—')
  set('Volume', '0.04')
  set('Unit', 'l')
  expect(after()).toBe('160 mL')
  fireEvent.click(screen.getByRole('button', { name: 'Replace fill or change setup' }))
  expect(after()).toBe('90 mL')
  cleanup()
  // Without a recorded first fill the total is only what was added at least.
  const open = { ...sealant, fill: { refilledMl: 30 } }
  show({ intent: 'swap', row: open, initialTypeKey: 'bike.tube', equipment: [], inventory: [wheel, open] })
  expect(screen.getByText('Filled so far').nextSibling).toHaveTextContent('at least 30 mL')
  expect(after()).toBe('No fill')
})

it('says how long ago each bottle to refill from was bought', () => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2026-12-19T12:00:00Z'))
  try {
    const where = { state: 'mounted' as const, active: true, free: false, reminders: true }
    const stored = { state: 'active' as const, active: true, free: true, reminders: true }
    const row = (id: string, kind: string, typeKey: string, at: WorkshopRow['at'], extra: Partial<WorkshopRow> = {}) =>
      ({
        name: id,
        typeKey,
        review: 'none',
        target: { kind, id },
        at,
        today: at,
        totals: {},
        lifetime: {},
        ...extra,
      }) as WorkshopRow
    const bike = row('bike', 'gear', 'bike', stored)
    const wheel = row('wheel', 'part', 'bike.wheel', { ...where, gearId: 'bike', slot: 'wheel_rear' })
    const sealant = row(
      'sealant',
      'part',
      'bike.tubeless_sealant',
      { ...where, gearId: 'bike', parentId: 'wheel', slot: 'sealant' },
      { fill: { initialMl: 90, refilledMl: 0 } },
    )
    const bottle = row('bottle', 'gear', 'bike.consumable.tire_sealant', stored, {
      name: 'Sealant bottle',
      age: { since: '2026-08-10', basis: 'purchase' },
    })
    show({ intent: 'work', row: sealant, equipment: [bike, bottle], inventory: [wheel, sealant], zone: 'UTC' })
    expect(screen.getByRole('option', { name: /Sealant bottle · bought 4 months ago/ })).toBeTruthy()
  } finally {
    vi.useRealTimers()
  }
})

it('asks what is added before where it goes and names the place on a mounted wheel by its side', () => {
  const row = (id: string, typeKey: string, kind: string, location: Partial<WorkshopRow['at']>): WorkshopRow => {
    const here = { state: 'mounted' as const, free: false, active: true, reminders: true, ...location }
    const template = gearSchema.templates?.find(entry => entry.key === typeKey)
    const definition = { typeKey, target: { kind, id }, template }
    return {
      name: id,
      typeKey,
      review: 'none',
      target: { kind, id },
      at: here,
      today: here,
      totals: {},
      lifetime: {},
      identity: { name: id, typeKey, definition },
    }
  }
  const bike = row('Commuter', 'bike', 'gear', { state: 'active' })
  const wheel = row('Wheel A', 'bike.wheel', 'part', { gearId: 'Commuter', slot: 'wheel_front' })
  show({ equipment: [bike], inventory: [wheel], gearId: 'Commuter' })
  const typeField = screen.getByRole('combobox', { name: 'Type' })
  const place = screen.getByRole('combobox', { name: 'Mount on' })
  expect(typeField.compareDocumentPosition(place) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  // No position is offered before the type says which ones fit.
  expect(screen.queryByRole('combobox', { name: /position/i })).toBeNull()
  type('Brake rotor')
  // The rotor goes on the wheel, which the bike offers together with its side.
  const position = screen.getByRole('combobox', { name: 'Position (optional)' })
  const front = screen.getByRole<HTMLOptionElement>('option', { name: /^Brake rotor, front · Wheel A/ })
  fireEvent.change(position, { target: { value: front.value } })
  expect(screen.getByRole('combobox', { name: 'Mount on' })).toHaveValue('part:Wheel A')
  expect(screen.getAllByRole('combobox', { name: 'Position' })[0]).toHaveDisplayValue('Brake rotor, front')
})

describe('A change the server refused', () => {
  const issue = (code: string) => ({ key: code, code, target, severity: 'blocking' })
  const refuse = async (review: ReturnType<typeof vi.fn>, refusal: object) => {
    submit()
    await act(async () => {
      review.mock.lastCall?.[2](refusal)
      await new Promise(resolve => requestAnimationFrame(resolve))
    })
  }
  const renderTime = () => <input aria-label="Date" />

  it('shows the reason at the field that settles it until the entries change', async () => {
    const { review } = show({ intent: 'retire', row: part, inventory: [part], renderTime })
    await refuse(review, { issues: [issue('dependentOperation'), issue('dependentOperation')] })
    const reason = screen.getByText(/A later recorded entry builds on the current state/)
    expect(reason.closest('[data-error~="time"]')).toContainElement(screen.getByLabelText('Date'))
    expect(document.activeElement).toContainElement(reason)
    set('Reason (optional)', 'worn')
    expect(screen.queryByText(/A later recorded entry/)).toBeNull()

    const entry = { target: part.target, operationId: 'op-7' }
    await refuse(review, { problem: { kind: 'invalid', reason: 'history', issues: [], entry } })
    expect(screen.getByRole('link', { name: 'View entry' })).toHaveAttribute(
      'href',
      `/gear?tab=history&component=${part.target.id}&focus=op-7`,
    )
    expect(screen.getByText(/contradicts the recorded history/).closest('[data-error~="time"]')).not.toBeNull()
  })

  it('drops the reason with another time and keeps one without a field of its own', async () => {
    const { review, rerender, view } = show({ intent: 'retire', row: part, inventory: [part], renderTime })
    await refuse(review, { issues: [issue('exclusiveAlternative'), issue('somethingNew')] })
    // Retiring offers no place to choose, so the reason stands above the buttons.
    const place = screen.getByText('Another part already occupies this exclusive position.')
    expect(place.closest('[data-error]')).toBeNull()
    expect(screen.getByText('Review the affected item before proceeding.')).toBeInTheDocument()
    rerender(view(false, { pastAt: '2026-03-01T00:00:00Z' }))
    expect(screen.queryByText('Another part already occupies this exclusive position.')).toBeNull()
  })

  it('waits with the review while the records of the chosen time are read', () => {
    show({ intent: 'retire', row: part, inventory: [part], waiting: true })
    expect(screen.getByRole('button', { name: 'Review changes' })).toBeDisabled()
    expect(screen.getByLabelText('Reason (optional)')).toBeEnabled()
  })
})
