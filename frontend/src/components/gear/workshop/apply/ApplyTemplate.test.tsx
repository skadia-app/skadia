import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, it, expect, vi } from 'vitest'
import type { WorkshopChange, WorkshopRow } from '@/api/workshop'
import { gearSchema } from '@/lib/generatedGearSchema'
import { i18n } from '@/i18n/i18n'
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
