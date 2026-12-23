import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, within, waitFor } from '@testing-library/react'
import { beforeEach, describe, it, expect, vi } from 'vitest'
import type { WorkshopChange, WorkshopRow } from '@/api/workshop'
import { gearSchema } from '@/lib/generatedGearSchema'
import { i18n } from '@/i18n/i18n'
import { ApplyTemplate } from './ApplyTemplate'
import { usePartDefaults } from './usePartDefaults'
import { PartEditor, type PartEditorContext } from '../PartEditor'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ units: 'metric' }) }))
vi.mock('@/lib/auth', () => ({ isAuthenticated: () => false, apiFetch: vi.fn() }))
const now = '2026-03-19T13:00:00Z'
const setup = { at: now, zone: 'UTC', renderTime: () => null, onCancel: vi.fn() }
beforeEach(async () => {
  await i18n.changeLanguage('en')
})
function show(ui: React.ReactNode) {
  const client = new QueryClient()
  client.setQueryData(['gear-schema', 0], { schema: gearSchema, etag: 'w1' })
  return render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}
const select = (name: string, value: string) => fireEvent.change(screen.getByLabelText(name), { target: { value } })
const submit = () => fireEvent.click(screen.getByRole('button', { name: 'Review changes' }))
const location = { state: 'mounted' as const, free: false, active: true, reminders: true }
function item(id: string, typeKey: string): WorkshopRow {
  const target = { kind: 'part', id }
  const at = { ...location }
  return {
    target,
    name: id,
    typeKey,
    at,
    today: at,
    review: 'none',
    lifetime: {},
    totals: {},
    identity: { name: id, typeKey, definition: { target, typeKey } },
  }
}
function Editor({
  source,
  inventory,
  onReview,
  intent,
}: {
  source: WorkshopRow
  inventory: WorkshopRow[]
  onReview: (changes: WorkshopChange[]) => void
  intent: 'work' | 'swap'
}) {
  const { applyDefaults, renderExtras } = usePartDefaults({ equipment: [], inventory, zone: 'UTC' })
  function onPlan(changes: WorkshopChange[], context: PartEditorContext) {
    const batch = applyDefaults(changes, context)
    if (batch) onReview(batch)
  }
  return (
    <PartEditor
      {...setup}
      equipment={[]}
      row={source}
      inventory={inventory}
      onReview={onPlan}
      intent={intent}
      renderExtras={renderExtras}
    />
  )
}
function job(source: WorkshopRow) {
  source.care = {
    tasks: null,
    measurements: null,
    forecasts: null,
    series: null,
    definitions: [
      {
        target: source.target,
        id: 'checkJob',
        key: 'customInspection',
        name: 'Inspect hardware',
        start: '2025-01-03T02:00:00Z',
        zone: 'UTC',
        conditions: [{ metric: 'elapsed_days', limit: 7 }],
      },
    ],
  } as WorkshopRow['care']
}
describe('Application and replacement flow', () => {
  it('creates a new root, a nested assembly and an accessory in a single review', () => {
    const review = vi.fn()
    const template = gearSchema.templates!.find(v => v.key === 'other')!
    show(<ApplyTemplate {...setup} equipment={[]} inventory={[]} template={template} onReview={review} />)
    select('Apply to', 'new')
    fireEvent.change(screen.getAllByLabelText('Name')[0], { target: { value: 'Travel kit' } })
    const first = screen.getAllByRole('combobox').find(element => element.querySelector('option[value="existing"]'))!
    fireEvent.change(first, { target: { value: 'new' } })
    const nested = screen
      .getAllByRole('combobox')
      .filter(element => element.querySelector('option[value="existing"]'))[1]
    fireEvent.change(nested, { target: { value: 'new' } })
    submit()
    expect(review).toHaveBeenCalledOnce()
    expect(review.mock.calls[0][0]).toMatchObject([
      {
        kind: 'create',
        target: { kind: 'gear', localRef: 'templateRoot' },
        data: { identity: { name: 'Travel kit' } },
      },
      { kind: 'create', data: { identity: { templateKey: 'case' } } },
      { kind: 'create' },
      { kind: 'move', data: { moves: [{ gearId: 'templateRoot' }, { slot: 'insert' }] } },
    ])
  })
  it('preselects the fixed positions of new equipment and leaves those an open setting decides', () => {
    const template = gearSchema.templates!.find(v => v.key === 'bike')!
    show(<ApplyTemplate {...setup} equipment={[]} inventory={[]} template={template} onReview={vi.fn()} />)
    select('Apply to', 'new')
    expect((screen.getByRole('combobox', { name: /Frame$/ }) as HTMLSelectElement).value).toBe('new')
    expect((screen.getByRole('combobox', { name: /Shock$/ }) as HTMLSelectElement).value).toBe('skip')
    // Everything left depends on a setting, so there is nothing to take blindly.
    expect(screen.queryByRole('button', { name: /open position/ })).toBeNull()
  })
  it.each([
    [undefined, 'skip'],
    ['full_suspension', 'new'],
  ])('takes the open positions that fit a frame design of %s', (design, shock) => {
    const template = gearSchema.templates!.find(v => v.key === 'bike')!
    const bike = { ...item('bike', 'bike'), target: { kind: 'gear', id: 'bike' } }
    bike.at = { state: 'active', active: true, free: false, reminders: true }
    bike.attributes = { 'bike.frame_design': design }
    show(
      <ApplyTemplate
        {...setup}
        equipment={[bike]}
        inventory={[]}
        target={bike}
        template={template}
        onReview={vi.fn()}
      />,
    )
    fireEvent.click(screen.getByRole('button', { name: /^Take all \d+ open positions$/ }))
    expect((screen.getByRole('combobox', { name: /Frame$/ }) as HTMLSelectElement).value).toBe('new')
    expect((screen.getByRole('combobox', { name: /Shock$/ }) as HTMLSelectElement).value).toBe(shock)
    expect(screen.queryByRole('button', { name: /open position/ })).toBeNull()
  })
  it('says that no part is created while no position is chosen', () => {
    const template = gearSchema.templates!.find(v => v.key === 'bike')!
    const bike = { ...item('bike', 'bike'), target: { kind: 'gear', id: 'bike' } }
    bike.at = { state: 'active', active: true, free: false, reminders: true }
    show(
      <ApplyTemplate
        {...setup}
        equipment={[bike]}
        inventory={[]}
        target={bike}
        template={template}
        onReview={vi.fn()}
      />,
    )
    expect(screen.getByText(/^No part will be created like this/)).toBeTruthy()
    fireEvent.change(screen.getByRole('combobox', { name: /Frame$/ }), { target: { value: 'new' } })
    expect(screen.queryByText(/^No part will be created like this/)).toBeNull()
  })
  it('shows positions a part without a position may fill as taken, not empty', () => {
    const template = gearSchema.templates!.find(v => v.key === 'bike')!
    const bike = { ...item('bike', 'bike'), target: { kind: 'gear', id: 'bike' } }
    bike.at = { state: 'active', active: true, free: false, reminders: true }
    const brake = item('Rear brake', 'bike.brake')
    brake.at = { ...brake.at, gearId: 'bike' }
    show(
      <ApplyTemplate
        {...setup}
        equipment={[bike]}
        inventory={[brake]}
        target={bike}
        template={template}
        onReview={vi.fn()}
      />,
    )
    const notes = screen.getAllByText('Mounted without a position, possibly here: Rear brake')
    expect(notes).toHaveLength(2)
    const takeAll = screen.getByRole('button', { name: /open position/ })
    fireEvent.click(takeAll)
    expect((screen.getByRole('combobox', { name: /Front brake$/ }) as HTMLSelectElement).value).toBe('skip')
    expect((screen.getByRole('combobox', { name: /Rear brake$/ }) as HTMLSelectElement).value).toBe('skip')
  })
  it('tells equipment of the same name apart in the choice of target', () => {
    const template = gearSchema.templates!.find(v => v.key === 'bike')!
    const commuter = (id: string, model: string) => {
      const row = { ...item(id, 'bike'), target: { kind: 'gear', id }, name: 'Commuter', model }
      row.at = { state: 'active', active: true, free: false, reminders: true }
      return row
    }
    show(
      <ApplyTemplate
        {...setup}
        equipment={[commuter('one', 'City 1'), commuter('two', 'City 2')]}
        inventory={[]}
        template={template}
        onReview={vi.fn()}
      />,
    )
    // Different models already tell them apart.
    const options = () => [...(screen.getByLabelText('Apply to') as HTMLSelectElement).options].map(o => o.textContent)
    expect(options()).toEqual(expect.arrayContaining(['Commuter · City 1', 'Commuter · City 2']))
    cleanup()
    // The same model is told apart by when each was added.
    const first = { ...commuter('one', 'City'), number: undefined }
    const second = { ...commuter('two', 'City') }
    const client = new QueryClient()
    client.setQueryData(['gear-schema', 0], { schema: gearSchema, etag: 'w1' })
    client.setQueryData(
      ['gear'],
      [
        { id: 'one', created_at: '2026-01-01T10:00:00Z' },
        { id: 'two', created_at: '2026-02-01T10:00:00Z' },
      ],
    )
    render(
      <QueryClientProvider client={client}>
        <ApplyTemplate {...setup} equipment={[first, second]} inventory={[]} template={template} onReview={vi.fn()} />
      </QueryClientProvider>,
    )
    const titles = options().filter(title => title?.startsWith('Commuter'))
    expect(titles).toHaveLength(2)
    expect(new Set(titles).size).toBe(2)
    expect(titles.every(title => title !== 'Commuter · City')).toBe(true)
  })
  it('shows positions an assembly fills as taken and names the assembly', () => {
    const template = gearSchema.templates!.find(v => v.key === 'bike')!
    const bike = { ...item('bike', 'bike'), target: { kind: 'gear', id: 'bike' } }
    bike.at = { state: 'active', active: true, free: false, reminders: true }
    const wheel = item('Back wheel', 'bike.wheel')
    wheel.at = { ...wheel.at, gearId: 'bike', slot: 'wheel_rear' }
    const tire = item('Grippy', 'bike.tire')
    tire.at = { ...tire.at, gearId: 'bike', parentId: wheel.target.id, slot: 'tire', position: 'tire_rear' }
    show(
      <ApplyTemplate
        {...setup}
        equipment={[bike]}
        inventory={[wheel, tire]}
        target={bike}
        template={template}
        onReview={vi.fn()}
      />,
    )
    const box = (name: RegExp) => screen.queryByRole<HTMLSelectElement>('combobox', { name })
    // The place is offered once, with the wheel that holds the tire.
    expect(screen.getByText('Grippy')).toBeTruthy()
    expect(box(/Rear tire \(Rear wheel\)$/)?.value).toBe('keep')
    expect(box(/Rear tire$/)).toBeNull()
    expect(box(/Front tire$/)?.value).toBe('skip')
    fireEvent.click(screen.getByRole('button', { name: /open position/ }))
    // The new front wheel gets the front tire; none is created next to it.
    expect(box(/Rear tire \(Rear wheel\)$/)?.value).toBe('keep')
    expect(box(/Front tire \(Front wheel\)$/)?.value).toBe('new')
    expect(box(/Front tire$/)).toBeNull()
    // Without its wheel in the template the tire is a part of the bike again.
    fireEvent.change(box(/Rear wheel$/)!, { target: { value: 'store' } })
    expect(screen.getByText('Mounted through an assembly: Grippy (Back wheel)')).toBeTruthy()
  })
  it('keeps the details of a position closed until something in them has to be settled', async () => {
    const template = gearSchema.templates!.find(v => v.key === 'bike')!
    show(<ApplyTemplate {...setup} equipment={[]} inventory={[]} template={template} onReview={vi.fn()} />)
    select('Apply to', 'new')
    const name = screen.getByDisplayValue('Frame')
    const details = name.closest('details')!
    expect(details.open).toBe(false)
    fireEvent.change(name, { target: { value: '' } })
    expect(details.open).toBe(true)
    // The parts inside a wheel are named on the closed list.
    const inside = screen.getByRole('combobox', { name: /Front tire \(Front wheel\)$/ }).closest('details')!
    expect(inside.open).toBe(false)
    expect(within(inside.querySelector('summary')!).getByText(/Front tire/)).toBeTruthy()
    // An open list does not turn the arrows of the closed details in it.
    fireEvent.click(inside.querySelector('summary')!)
    const [own, ...others] = inside.querySelectorAll('summary > svg')
    await waitFor(() => expect(own).toHaveClass('rotate-90'))
    expect(others.length).toBeGreaterThan(0)
    for (const arrow of others) expect(arrow).not.toHaveClass('rotate-90')
  })
  it('states a reminder the same way before and after a position is chosen', () => {
    const template = gearSchema.templates!.find(v => v.key === 'bike')!
    show(<ApplyTemplate {...setup} equipment={[]} inventory={[]} template={template} onReview={vi.fn()} />)
    select('Apply to', 'new')
    // Nothing names a lead for these rules, so the usual one applies in both places.
    expect(screen.getAllByText(/: After .* · Reminder .* earlier$/).length).toBeGreaterThan(0)
    expect(screen.queryByText(/No reminder beforehand/)).toBeNull()
  })
  it('sums up the result and names both positions that need the same place, keeping what was entered', () => {
    const review = vi.fn()
    const template = gearSchema.templates!.find(v => v.key === 'bike')!
    const bike = { ...item('bike', 'bike'), target: { kind: 'gear', id: 'bike' } }
    bike.at = { state: 'active', active: true, free: false, reminders: true }
    const saddle = item('Old saddle', 'bike.saddle')
    saddle.at = { ...saddle.at, gearId: 'bike', slot: 'saddle' }
    show(
      <ApplyTemplate
        {...setup}
        equipment={[bike]}
        inventory={[saddle]}
        target={bike}
        template={template}
        onReview={review}
      />,
    )
    const box = (name: RegExp) => screen.getByRole('combobox', { name }) as HTMLSelectElement
    const choose = (name: RegExp, value: string) => fireEvent.change(box(name), { target: { value } })
    expect(screen.getByText('0 new parts · 0 replaced · 1 unchanged')).toBeTruthy()
    choose(/Front tire$/, 'new')
    choose(/Front wheel$/, 'new')
    choose(/Front tire \(Front wheel\)$/, 'new')
    choose(/Saddle$/, 'new')
    expect(screen.getByText('3 new parts · 1 replaced · 0 unchanged')).toBeTruthy()
    fireEvent.click(screen.getByRole('checkbox', { name: /Old saddle/ }))
    fireEvent.change(screen.getByDisplayValue('Saddle'), { target: { value: 'Soft saddle' } })
    choose(/Saddle$/, 'keep')
    choose(/Saddle$/, 'new')
    expect(screen.getByText('Replaced: Saddle: Soft saddle instead of Old saddle')).toBeTruthy()
    submit()
    expect(review).not.toHaveBeenCalled()
    expect(within(screen.getByRole('alert')).getAllByRole('button')).toHaveLength(2)
    fireEvent.click(screen.getByRole('button', { name: 'Go to Front tire (Front wheel)' }))
    expect(document.activeElement).toBe(box(/Front tire \(Front wheel\)$/))
    fireEvent.click(screen.getByRole('button', { name: 'Leave out Front tire' }))
    submit()
    expect(review).toHaveBeenCalledOnce()
    expect(review.mock.calls[0][0]).toContainEqual(
      expect.objectContaining({
        kind: 'create',
        data: expect.objectContaining({ identity: expect.objectContaining({ name: 'Soft saddle' }) }),
      }),
    )
    // What the template was applied to is shown afterwards.
    expect(review.mock.calls[0][1]).toEqual(bike.target)
  })
  it('adds just the chosen recurring task to a replacement and keeps the editor fields', () => {
    const review = vi.fn(),
      parent = item('wheel', 'bike.wheel'),
      source = item('spokes', 'bike.spoke')
    source.at.parentId = parent.target.id
    source.at.slot = 'spoke'
    job(source)
    const inventory = [parent, source]
    show(<Editor intent="swap" source={source} inventory={inventory} onReview={review} />)
    // The choice names the task and asks where its value comes from.
    const choice = screen.getByRole('combobox', { name: 'Take “Inspect hardware” from' })
    expect(choice.querySelector('option[value=""]')?.textContent).toBe('Choose a source…')
    // Copying the old part's intervals sits with the other maintenance choices, after the part's own fields.
    const copy = screen.getByRole('checkbox', { name: 'Copy recurring maintenance intervals' })
    expect(copy.compareDocumentPosition(choice) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    const reason = screen.getByRole('textbox', { name: 'Reason (optional)' })
    expect(reason.compareDocumentPosition(copy) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(screen.getAllByRole('checkbox', { name: 'Copy recurring maintenance intervals' })).toHaveLength(1)
    select('Name', 'Replacement')
    submit()
    expect(review).toHaveBeenCalledOnce()
    expect(review.mock.calls[0][0]).toMatchObject([
      { kind: 'create', data: { identity: { name: 'Replacement' } } },
      { kind: 'move' },
      {
        kind: 'service',
        target: { kind: 'part', localRef: 'newPart' },
        data: { service: { task: { name: 'Inspect hardware', start: now } } },
      },
    ])
  })
  it('keeps decisions on intervals while more is copied from the old part', () => {
    const parent = item('wheel', 'bike.wheel'),
      source = item('spokes', 'bike.spoke')
    source.at.parentId = parent.target.id
    source.at.slot = 'spoke'
    source.attributes = { quantity: 32 }
    job(source)
    show(<Editor intent="swap" source={source} inventory={[parent, source]} onReview={vi.fn()} />)
    const lastDone = () => screen.getByLabelText<HTMLInputElement>(/^“Inspect hardware” last done/)
    fireEvent.change(lastDone(), { target: { value: '2026-02-01' } })
    fireEvent.click(screen.getByRole('checkbox', { name: /32$/ }))
    expect(lastDone().value).toBe('2026-02-01')
    // Without the old intervals there is nothing to date; taking them again brings the date back.
    const copy = screen.getByRole('checkbox', { name: 'Copy recurring maintenance intervals' })
    fireEvent.click(copy)
    expect(screen.queryByLabelText(/last done/)).toBeNull()
    fireEvent.click(copy)
    expect(lastDone().value).toBe('2026-02-01')
  })
  it('marks a selected task complete as part of a refill without creating another service entry', () => {
    const review = vi.fn(),
      parent = item('wheel', 'bike.wheel'),
      source = item('sealant', 'bike.tubeless_sealant')
    source.at.parentId = parent.target.id
    job(source)
    const condition = { metric: 'elapsed_days', limit: 7, minimum: 5, maximum: 5, value: 5, remaining: 2 }
    source.care!.tasks = [
      {
        id: 'checkJob',
        state: 'current',
        primary: 0,
        conditions: [{ ...condition, state: 'current', complete: true }],
      },
    ] as never
    show(<Editor intent="work" source={source} inventory={[parent, source]} onReview={review} />)
    select('Volume', '25')
    // Where the interval stands and what becomes of it shows before anything is saved.
    expect(screen.getByText('2 days remaining')).toBeTruthy()
    expect(screen.getByText('Keeps running unchanged.')).toBeTruthy()
    fireEvent.click(screen.getByRole('checkbox', { name: 'Inspect hardware' }))
    expect(screen.getByText('Restarts with this work.')).toBeTruthy()
    submit()
    expect(review).toHaveBeenCalledOnce()
    expect(review.mock.calls[0][0]).toMatchObject([
      { kind: 'work', data: { actions: [{ kind: 'refill', taskIds: ['checkJob'] }] } },
    ])
  })
})
