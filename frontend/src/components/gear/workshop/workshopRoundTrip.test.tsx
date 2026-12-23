/**
 * Confirms batches through the real preview and commit components against the
 * stateful workshop fake, drops every client cache and checks what the next
 * load shows. Acceptance cases (workshop spec) and what is covered here:
 *
 * 2   wheel swap hands the cassette over atomically; a stale revision leaves no
 *     half mounting; a repeated or double submit applies once. Past usage: backend.
 * 5   two accounts create a same-named personal type; catalogs stay apart.
 *     Search, export, deletion and old histories: backend.
 * 8   a template group that is switched off creates no instance. Suspension
 *     dependent offers and yearly comparison: backend.
 * 10  initial fill and top-ups are recorded as separate, single operations;
 *     amounts, last fill, costs: backend.
 * 11  fill stays with the wheel in storage; invalid spoke counts send nothing,
 *     a valid one is recorded; aborted review changes nothing. Counters: backend.
 * 14  insoles move between pairs of shoes. Usage totals: backend.
 * 18  a repeated request id counts once; fills travel with the wheel.
 * 21  only the chosen group (tasks or technical details) is carried over.
 *     Receipt ownership and rule conflicts: backend.
 * 24  parts from basic details; aborted edit keeps the stored state. Template
 *     copy and type change confirmation: unit tests of the editors.
 * 26-28 conversion to a stored part once, link with conflicting opening
 *     balances blocked until one source is chosen, takeover before any other
 *     change. Counting of 30 km, receipts, re-import: backend.
 * 29  not covered (history corrections have their own tests).
 * 31  a part moves from the equipment onto an assembly. Usage and automatic
 *     rebuild proposals: backend.
 * Also: stale revision shows a conflict and keeps the draft; account switch
 * (with and within a session) never shows the previous account's rows.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { useEffect, type ComponentProps, type ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  useWorkshop,
  type WorkshopRow,
  type WorkshopChange,
  type WorkshopOperation,
  type WorkshopView,
} from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { authSession, resetAuthSession } from '@/lib/authSession'
import { gearSchema } from '@/lib/generatedGearSchema'
import type { Gear } from '@/api/types'
import { ReviewCenter } from './review/ReviewCenter'
import { reviewChange } from './review/reviewModel'
import { createWorkshopServer, fakeRow, type WorkshopFakeServer } from '@/test/workshopFakeServer'
import { usePartDefaults } from './apply/usePartDefaults'
import { ApplyTemplate } from './apply/ApplyTemplate'
import { CatalogManager } from './catalog/CatalogManager'
import { pick } from '@/test/picker'
import { mergeDraft } from './catalog/model'
import { EquipmentEditor } from './equipment/EquipmentEditor'
import { PartEditor } from './PartEditor'
import { type StartReview, useConfirmation } from './WorkshopConfirmation'
import { nameOf } from './rows'

const { apiClient, apiFetch, auth, owner } = vi.hoisted(() => ({
  apiClient: vi.fn(),
  apiFetch: vi.fn(),
  auth: { on: false },
  owner: vi.fn(() => 'a'),
}))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient,
}))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: owner,
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))
vi.mock('@/lib/auth', () => ({ isAuthenticated: () => auth.on, apiFetch }))

const at = '2026-03-19T13:00:00Z'
let server: WorkshopFakeServer
// Every row name any rendered view has shown, in render order.
const visible: string[] = []

beforeEach(async () => {
  await i18n.changeLanguage('en')
  owner.mockReturnValue('a')
  visible.length = 0
  auth.on = false
})
afterEach(() => {
  apiClient.mockReset()
  apiFetch.mockReset()
})

function connect(seeds: Parameters<typeof createWorkshopServer>[0]) {
  server = createWorkshopServer(seeds, () => owner())
  apiClient.mockImplementation((path: string, options?: object) => server.handle(path, options))
  return server
}

interface EditorContext {
  view: WorkshopView
  start: StartReview
}

function Page({ editor }: { editor?: (context: EditorContext) => ReactNode }) {
  const items = useWorkshop({ limit: 200 })
  const operations = useWorkshop({ section: 'operations', limit: 200 })
  if (!items.data || !operations.data) return <p>Loading workshop</p>
  return <Loaded view={items.data} operations={operations.data.operations} editor={editor} />
}

/** Rows and operations exactly as the user would read them from the loaded view. */
function Loaded({
  view,
  operations,
  editor,
}: {
  view: WorkshopView
  operations: WorkshopOperation[]
  editor?: (context: EditorContext) => ReactNode
}) {
  const { start, confirmation } = useConfirmation(view, view.items, {})
  const names = new Map(view.items.map(row => [row.target.id, row.name]))
  useEffect(() => {
    visible.push(...view.items.map(row => row.name))
  })
  return (
    <>
      <ul aria-label="Persisted">
        {view.items.map(row => (
          <li key={row.target.id}>
            {[
              nameOf(row),
              row.today.state,
              names.get(row.today.parentId ?? '') ?? names.get(row.today.gearId ?? '') ?? '-',
            ].join('|')}
          </li>
        ))}
      </ul>
      <ul aria-label="Operations">
        {operations.map(op => (
          <li key={op.id}>{[op.kind, names.get(op.target.id) ?? op.target.id, ...details(op)].join('|')}</li>
        ))}
      </ul>
      <p aria-label="Activated">{String(view.activated)}</p>
      {editor?.({ view, start })}
      {confirmation}
    </>
  )
}

function details(op: WorkshopOperation) {
  const data = (op.data ?? {}) as Record<string, any>
  return [
    ...(data.actions ?? []).map((a: any) => [a.kind, a.volume, a.unit, a.count].filter(v => v !== undefined).join(' ')),
    data.service?.task?.name,
    data.conversion && [data.conversion.action, JSON.stringify(data.conversion.openingChoices ?? {})].join(' '),
    data.zone,
    Object.keys(data.identity?.attributes ?? {}).length ? JSON.stringify(data.identity.attributes) : undefined,
  ].filter(Boolean)
}

function mount(ui: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['gear-schema', authSession.revision], { schema: gearSchema, etag: 'w1' })
  return render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}
/** Drops every client-side cache and loads the view again from the server. */
async function reload() {
  const view = mount(<Page />)
  await screen.findByRole('list', { name: 'Persisted' })
  return view
}
const list = (name: string) =>
  within(screen.getByRole('list', { name }))
    .queryAllByRole('listitem')
    .map(li => li.textContent)
const persisted = () => list('Persisted')
const operations = () => list('Operations')

const set = (name: string | RegExp, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } })
function type(label: string) {
  const input = screen.getByRole('combobox', { name: 'Type' })
  fireEvent.focus(input)
  fireEvent.change(input, { target: { value: label } })
  fireEvent.click(screen.getByRole('option', { name: new RegExp(label, 'i') }))
}
const review = () => fireEvent.click(screen.getByRole('button', { name: 'Review changes' }))
const apply = async () =>
  fireEvent.click(await screen.findByRole('button', { name: i18n.t('workshop.changes.preview.confirm') }))
const back = () => fireEvent.click(screen.getByRole('button', { name: i18n.t('workshop.changes.preview.back') }))

const mounted = (gearId: string, parentId?: string, slot?: string) => {
  const location = { state: 'mounted', free: false, active: true, reminders: true, gearId, parentId, slot } as const
  return { today: location, at: location }
}
const activeState = { state: 'active', free: false, active: true, reminders: true } as const
const bike = fakeRow('gear', 'bike', 'Tourenrad', 'bike', { scope: 'bike' })
const wheel = fakeRow('part', 'wheel', 'Laufrad alt', 'bike.wheel', { number: 1, ...mounted('bike') })
const cassette = fakeRow('part', 'cassette', 'Kassette', 'bike.cassette', { number: 2, ...mounted('bike', 'wheel') })
const baseline = ['Tourenrad|active|-', 'Laufrad alt #1|mounted|Tourenrad', 'Kassette #2|mounted|Laufrad alt']

type EditorProps = Partial<ComponentProps<typeof PartEditor>> & { source?: string }
const parts = (view: WorkshopView) => view.items.filter(row => row.target.kind === 'part')
const gears = (view: WorkshopView) => view.items.filter(row => row.target.kind === 'gear')
const partEditor =
  ({ source, ...props }: EditorProps = {}) =>
  ({ view, start }: EditorContext) => (
    <PartEditor
      at={at}
      intent="create"
      row={source ? view.items.find(r => r.target.id === source) : undefined}
      equipment={gears(view)}
      inventory={parts(view)}
      onCancel={vi.fn()}
      onReview={(changes: WorkshopChange[]) => start(changes, () => {})}
      renderTime={() => null}
      {...props}
    />
  )
async function open(editor: ReturnType<typeof partEditor>) {
  const view = mount(<Page editor={editor} />)
  await screen.findByRole('list', { name: 'Persisted' })
  return view
}

describe('part editor round trips', () => {
  it('creates a part from its basic details and shows it after a reload', async () => {
    connect({ a: { rows: [] } })
    const editor = await open(partEditor())
    type('Rim tape')
    set('Name', 'Road')
    review()
    await apply()
    await waitFor(() => expect(persisted()).toEqual(['Road #1|stored|-']))
    editor.unmount()
    await reload()
    expect(persisted()).toEqual(['Road #1|stored|-'])
    expect(operations()).toEqual(['create|Road'])
  })

  it('tells equipment of the same name apart in the preview, as in the choice before', async () => {
    const twin = (id: string, model: string) => fakeRow('gear', id, 'Commuter', 'bike', { scope: 'bike', model })
    connect({ a: { rows: [twin('one', 'City 1'), twin('two', 'City 2'), bike] } })
    await open(partEditor())
    type('Bell')
    set('Name', 'Ding')
    set('Mount on', 'gear:two')
    review()
    const dialog = within(await screen.findByRole('dialog'))
    expect((await dialog.findAllByText(/Commuter · City 2/)).length).toBeGreaterThan(0)
    expect(dialog.queryByText(/City 1/)).toBeNull()
  })

  it('keeps the stored state when the review is abandoned, and the draft in the editor', async () => {
    connect({ a: { rows: [bike, wheel, cassette] } })
    const editor = await open(partEditor({ intent: 'swap', source: 'wheel' }))
    set('Name', 'Laufrad neu')
    fireEvent.change(screen.getByLabelText(/^Kassette/), { target: { value: 'take' } })
    review()
    await screen.findByRole('button', { name: 'Apply change' })
    back()
    expect(screen.getByLabelText('Name')).toHaveValue('Laufrad neu')
    expect(server.commits()).toHaveLength(0)
    editor.unmount()
    await reload()
    expect(persisted()).toEqual(baseline)
    expect(operations()).toEqual([])
  })

  it('swaps a wheel and hands its cassette over in one step that is visible after a reload', async () => {
    connect({ a: { rows: [bike, wheel, cassette] } })
    const editor = await open(partEditor({ intent: 'swap', source: 'wheel' }))
    set('Name', 'Laufrad neu')
    fireEvent.change(screen.getByLabelText(/^Kassette/), { target: { value: 'take' } })
    review()
    await apply()
    await waitFor(() => expect(persisted()).toContain('Laufrad neu #3|mounted|Tourenrad'))
    editor.unmount()
    await reload()
    expect(persisted()).toEqual([
      'Tourenrad|active|-',
      'Laufrad alt #1|stored|-',
      'Kassette #2|mounted|Laufrad neu',
      'Laufrad neu #3|mounted|Tourenrad',
    ])
    expect(operations()).toEqual(['create|Laufrad neu', 'move|Laufrad neu'])
  })

  it('shows a conflict for a stale revision, keeps the draft and applies it once refreshed', async () => {
    connect({ a: { rows: [bike, wheel, cassette] } })
    const editor = await open(partEditor({ intent: 'swap', source: 'wheel' }))
    set('Name', 'Laufrad neu')
    fireEvent.change(screen.getByLabelText(/^Kassette/), { target: { value: 'take' } })
    review()
    await screen.findByRole('button', { name: 'Apply change' })
    server.foreignWrite(fakeRow('part', 'bell', 'Klingel', 'bike.bell'))
    fireEvent.click(screen.getByRole('button', { name: 'Apply change' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Your equipment has changed in the meantime')
    expect(screen.getByLabelText('Name')).toHaveValue('Laufrad neu')
    // The rejected batch left no half-finished mounting behind.
    expect(
      server.rows().map(row => [row.name, row.today.state, row.today.parentId ?? row.today.gearId ?? '-']),
    ).toEqual([
      ['Tourenrad', 'active', '-'],
      ['Laufrad alt', 'mounted', 'bike'],
      ['Kassette', 'mounted', 'wheel'],
      ['Klingel', 'stored', '-'],
    ])
    fireEvent.click(screen.getByRole('button', { name: 'Check again' }))
    await apply()
    await waitFor(() => expect(server.operations()).toHaveLength(2))
    editor.unmount()
    await reload()
    expect(persisted()).toEqual([
      'Tourenrad|active|-',
      'Laufrad alt #1|stored|-',
      'Kassette #2|mounted|Laufrad neu',
      'Klingel|stored|-',
      'Laufrad neu #4|mounted|Tourenrad',
    ])
  })

  it('ignores a second click on the confirmation while the first is being saved', async () => {
    connect({ a: { rows: [bike, wheel, cassette] } })
    const editor = await open(partEditor({ intent: 'swap', source: 'wheel' }))
    set('Name', 'Laufrad neu')
    review()
    const confirm = await screen.findByRole('button', { name: 'Apply change' })
    fireEvent.click(confirm)
    fireEvent.click(confirm)
    await waitFor(() => expect(server.operations()).toHaveLength(2))
    expect(server.commits()).toHaveLength(1)
    editor.unmount()
    await reload()
    expect(persisted().filter(row => row.startsWith('Laufrad neu'))).toHaveLength(1)
  })

  it('applies a confirmation whose response was lost exactly once when it is retried', async () => {
    connect({ a: { rows: [bike, wheel, cassette] } })
    const editor = await open(partEditor({ intent: 'swap', source: 'wheel' }))
    set('Name', 'Laufrad neu')
    review()
    server.loseNextCommitResponse()
    await apply()
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be verified')
    expect(screen.getByRole('button', { name: 'Close' })).toBeEnabled()
    fireEvent.click(screen.getByRole('button', { name: 'Retry saving' }))
    await waitFor(() => expect(persisted()).toContain('Laufrad neu #3|mounted|Tourenrad'))
    const [first, second] = server.commits()
    expect((second.body as { requestId: string }).requestId).toBe((first.body as { requestId: string }).requestId)
    editor.unmount()
    await reload()
    expect(persisted().filter(row => row.startsWith('Laufrad neu'))).toHaveLength(1)
    expect(operations()).toEqual(['create|Laufrad neu', 'move|Laufrad neu'])
  })
})

const sealant = fakeRow('part', 'sealant', 'Dichtmilch', 'bike.tubeless_sealant', {
  number: 3,
  ...mounted('bike', 'wheel'),
})
const spokes = fakeRow('part', 'spokes', 'Speichen', 'bike.spoke', {
  number: 4,
  attributes: { quantity: 32 },
  ...mounted('bike', 'wheel', 'spoke'),
})

describe('assembly work round trips', () => {
  it('records each top-up once, also when the response to a repeated confirmation is lost', async () => {
    connect({ a: { rows: [bike, wheel, sealant] } })
    const editor = await open(partEditor({ intent: 'work', source: 'sealant' }))
    set('Volume', '35')
    review()
    await apply()
    await waitFor(() => expect(operations()).toHaveLength(1))
    set('Volume', '46')
    review()
    server.loseNextCommitResponse()
    await apply()
    fireEvent.click(await screen.findByRole('button', { name: 'Retry saving' }))
    await waitFor(() => expect(server.operations()).toHaveLength(2))
    editor.unmount()
    await reload()
    expect(operations()).toEqual(['work|Dichtmilch|refill 35 ml', 'work|Dichtmilch|refill 46 ml'])
    expect(server.commits().map(call => (call.body as { requestId: string }).requestId)).toSatisfy(
      (ids: string[]) => new Set(ids).size === 2 && ids.length === 3,
    )
  })

  it('keeps the fill with its wheel when the wheel goes into storage', async () => {
    connect({ a: { rows: [bike, wheel, sealant] } })
    const editor = await open(partEditor({ intent: 'store', source: 'wheel' }))
    review()
    await apply()
    await waitFor(() => expect(server.operations()).toHaveLength(1))
    editor.unmount()
    await reload()
    expect(persisted()).toEqual(['Tourenrad|active|-', 'Laufrad alt #1|stored|-', 'Dichtmilch #3|mounted|Laufrad alt'])
    expect(operations()).toEqual(['move|Laufrad alt'])
  })

  it('sends only valid partial spoke replacements and leaves the set untouched', async () => {
    connect({ a: { rows: [bike, wheel, spokes] } })
    const editor = await open(partEditor({ intent: 'work', source: 'spokes' }))
    for (const count of ['0', '1.5', '33', '32']) {
      set('Number replaced', count)
      review()
    }
    expect(server.calls.some(call => call.path.endsWith('/preview'))).toBe(false)
    expect(screen.getByRole('alert')).toBeInTheDocument()
    set('Number replaced', '2')
    review()
    await apply()
    await waitFor(() => expect(server.operations()).toHaveLength(1))
    editor.unmount()
    await reload()
    expect(operations()).toEqual(['work|Speichen|partialReplacement 2'])
    expect(persisted()).toContain('Speichen #4|mounted|Laufrad alt')
  })
})

describe('transfer round trips', () => {
  it('moves a part from the equipment onto an assembly and keeps it there after a reload', async () => {
    const tire = fakeRow('part', 'tire', 'Reifen', 'bike.tire', { number: 3, ...mounted('bike') })
    // Only an assembly with a position for tires takes the tire.
    const template = gearSchema.templates?.find(item => item.key === 'bike.wheel')
    const assembly = {
      ...wheel,
      identity: { ...wheel.identity, definition: { ...wheel.identity?.definition, template } },
    }
    connect({ a: { rows: [bike, assembly as typeof wheel, tire] } })
    const editor = await open(partEditor({ intent: 'transfer', source: 'tire' }))
    set('Mount on', 'part:wheel')
    review()
    await apply()
    await waitFor(() => expect(server.operations()).toHaveLength(1))
    editor.unmount()
    await reload()
    expect(persisted()).toContain('Reifen #3|mounted|Laufrad alt')
    expect(operations()).toEqual(['move|Reifen'])
  })
})

describe('replacement round trips', () => {
  const pairA = fakeRow('gear', 'pairA', 'Schuhe A', 'shoes')
  const pairB = fakeRow('gear', 'pairB', 'Schuhe B', 'shoes')
  const insole = fakeRow('part', 'insole', 'Einlegesohle', 'insole', { number: 1, ...mounted('pairA') })

  it('moves insoles between pairs of shoes', async () => {
    connect({ a: { rows: [pairA, pairB, insole] } })
    const editor = await open(partEditor({ intent: 'transfer', source: 'insole' }))
    set('Mount on', 'gear:pairB')
    review()
    await apply()
    await waitFor(() => expect(server.operations()).toHaveLength(1))
    editor.unmount()
    await reload()
    expect(persisted()).toContain('Einlegesohle #1|mounted|Schuhe B')
  })

  function Defaults({ view, start, intent }: EditorContext & { intent: 'swap' }) {
    const { applyDefaults, renderExtras } = usePartDefaults({
      equipment: gears(view),
      inventory: parts(view),
      zone: view.zone,
    })
    return (
      <PartEditor
        at={at}
        intent={intent}
        row={view.items.find(row => row.target.id === 'spokes')}
        equipment={gears(view)}
        inventory={parts(view)}
        onCancel={vi.fn()}
        onReview={(changes: WorkshopChange[], context) => {
          const batch = applyDefaults(changes, context)
          if (batch) start(batch)
        }}
        renderTime={() => null}
        renderExtras={renderExtras}
      />
    )
  }
  const job = {
    tasks: null,
    measurements: null,
    forecasts: null,
    series: null,
    definitions: [
      {
        target: { kind: 'part', id: 'spokes' },
        id: 'checkJob',
        key: 'customInspection',
        name: 'Inspect hardware',
        start: '2025-01-03T02:00:00Z',
        zone: 'UTC',
        conditions: [{ metric: 'elapsed_days', limit: 7 }],
      },
    ],
  } as unknown as WorkshopRow['care']
  const worn = (): WorkshopRow =>
    fakeRow('part', 'spokes', 'Speichen', 'bike.spoke', {
      number: 4,
      attributes: { quantity: 32 },
      care: job,
      ...mounted('bike', 'wheel', 'spoke'),
    })

  it('carries over only the recurring tasks and none of the technical details when asked', async () => {
    connect({ a: { rows: [bike, wheel, worn()] } })
    const editor = mount(<Page editor={context => <Defaults {...context} intent="swap" />} />)
    await screen.findByRole('list', { name: 'Persisted' })
    set('Name', 'Ersatz')
    review()
    await apply()
    await waitFor(() => expect(server.operations()).toHaveLength(3))
    editor.unmount()
    await reload()
    expect(operations()).toEqual(['create|Ersatz', 'move|Ersatz', 'service|Ersatz|Inspect hardware'])
  })

  it('carries over only technical details when the tasks are left out', async () => {
    connect({ a: { rows: [bike, wheel, worn()] } })
    const editor = mount(<Page editor={context => <Defaults {...context} intent="swap" />} />)
    await screen.findByRole('list', { name: 'Persisted' })
    set('Name', 'Ersatz')
    fireEvent.click(screen.getByRole('checkbox', { name: 'Copy recurring maintenance intervals' }))
    fireEvent.click(screen.getByText('Copy technical details'))
    fireEvent.click(screen.getByRole('checkbox', { name: /^Quantity/ }))
    review()
    await apply()
    await waitFor(() => expect(server.operations()).toHaveLength(2))
    editor.unmount()
    await reload()
    expect(operations().map(row => row.split('|').slice(0, 2).join('|'))).toEqual(['create|Ersatz', 'move|Ersatz'])
    expect(operations()[0]).toContain('quantity')
  })
})

describe('template round trips', () => {
  const template = gearSchema.templates!.find(item => item.key === 'other')!
  const choices = () =>
    screen.getAllByRole('combobox').filter(element => element.querySelector('option[value="existing"]'))

  it.each([
    ['skip', 2],
    ['new', 3],
  ] as const)('creates the nested group only when it is chosen (%s)', async (mode, instances) => {
    connect({ a: { rows: [] } })
    const editor = mount(
      <Page
        editor={({ view, start }) => (
          <ApplyTemplate
            at={at}
            zone="UTC"
            equipment={gears(view)}
            inventory={parts(view)}
            template={template}
            renderTime={() => null}
            onCancel={vi.fn()}
            onReview={changes => start(changes, () => {})}
          />
        )}
      />,
    )
    await screen.findByRole('list', { name: 'Persisted' })
    set('Apply to', 'new')
    fireEvent.change(screen.getAllByLabelText('Name')[0], { target: { value: 'Travel kit' } })
    fireEvent.change(choices()[0], { target: { value: 'new' } })
    fireEvent.change(choices()[1], { target: { value: mode } })
    review()
    await apply()
    await waitFor(() => expect(server.operations().length).toBeGreaterThan(0))
    editor.unmount()
    await reload()
    const rows = persisted()
    expect(rows).toHaveLength(instances)
    expect(rows.slice(0, 2)).toEqual(['Travel kit|active|-', 'Case #1|mounted|Travel kit'])
    expect(operations().filter(row => row.startsWith('create'))).toHaveLength(instances)
  })
})

describe('equipment round trips', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })
  const target = { kind: 'gear', id: 'existing' }
  const stored: WorkshopRow = fakeRow('gear', 'existing', 'Tourenrad', 'bike', {
    scope: 'bike',
    identity: {
      name: 'Tourenrad',
      typeKey: 'bike',
      scope: 'bike',
      condition: 'used',
      attributes: { 'bike.geometry': { reach: 30 }, 'legacy.field': 'retained' },
      definition: { target, typeKey: 'bike', scope: 'bike' },
    },
  })
  const gear = {
    id: target.id,
    user_id: 'a',
    name: 'Alias',
    type: 'bike',
    scope: 'bike',
    status: 'active',
    is_retired: false,
    created_at: at,
  } as Gear

  it('renames equipment without losing stored attributes', async () => {
    connect({ a: { rows: [stored] } })
    const editor = mount(
      <Page
        editor={({ start }) => (
          <EquipmentEditor
            intent="edit"
            at={at}
            gear={gear}
            row={stored}
            onClose={vi.fn()}
            onReview={changes => start(changes, () => {})}
          />
        )}
      />,
    )
    await screen.findByRole('list', { name: 'Persisted' })
    set('Name *', 'Reiserad')
    fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
    await apply()
    await waitFor(() => expect(server.operations()).toHaveLength(1))
    editor.unmount()
    await reload()
    expect(persisted()).toEqual(['Reiserad|active|-'])
    expect(operations()[0]).toContain('"legacy.field":"retained"')
  })

  it('retires equipment and shows the state after a reload', async () => {
    connect({ a: { rows: [stored] } })
    const editor = mount(
      <Page
        editor={({ start }) => (
          <EquipmentEditor
            intent="status"
            status="retired"
            at={at}
            row={stored}
            onClose={vi.fn()}
            onReview={changes => start(changes, () => {})}
          />
        )}
      />,
    )
    await screen.findByRole('list', { name: 'Persisted' })
    fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
    await apply()
    await waitFor(() => expect(server.operations()).toHaveLength(1))
    editor.unmount()
    await reload()
    expect(persisted()).toEqual(['Tourenrad|retired|-'])
  })
})

describe('personal catalog round trips', () => {
  // The schema endpoint answers with the account's own saved layer on top of the shared definitions.
  beforeEach(() => {
    auth.on = true
    apiFetch.mockImplementation(async () =>
      Response.json(mergeDraft(gearSchema, server.catalog() ?? {}), { headers: { ETag: `"${server.revision()}"` } }),
    )
  })
  const manager = ({ view, start }: EditorContext) => (
    <CatalogManager revision={view.revision} onReview={(changes, revision, saved) => start(changes, saved, revision)} />
  )
  async function createType(name: string) {
    const editor = mount(<Page editor={manager} />)
    await screen.findByRole('searchbox')
    fireEvent.click(screen.getByRole('button', { name: 'Part types' }))
    fireEvent.click(screen.getByRole('button', { name: 'New part type' }))
    set('Name', name)
    pick('Takes details from', 'Spoke')
    fireEvent.click(screen.getByRole('button', { name: 'Review changes' }))
    await apply()
    await waitFor(() => expect(server.operations()).toHaveLength(1))
    editor.unmount()
  }
  const listed = async () => {
    const editor = mount(<Page editor={manager} />)
    await screen.findByRole('searchbox')
    fireEvent.click(screen.getByRole('button', { name: 'Part types' }))
    return editor
  }

  // Four full editor sessions; they need more than the usual limit on a loaded machine.
  it('keeps same-named personal types of two accounts apart', { timeout: 30_000 }, async () => {
    connect({ a: {}, b: {} })
    await createType('Antrieb')
    owner.mockReturnValue('b')
    await createType('Antrieb')
    expect(server.catalog('a')?.componentTypes).toHaveLength(1)
    expect(server.catalog('b')?.componentTypes).toHaveLength(1)
    expect(server.operations('a')).toHaveLength(1)
    expect(server.operations('b')).toHaveLength(1)
    for (const account of ['a', 'b']) {
      owner.mockReturnValue(account)
      const editor = await listed()
      expect(await screen.findAllByText('Antrieb')).toHaveLength(1)
      editor.unmount()
    }
  })
})

describe('review round trips', () => {
  const t = (key: string, options: Record<string, unknown> = {}) => i18n.t(key, options) as string
  const legacy = fakeRow('gear', 'legacy-chain', 'Kette alt', 'bike.chain', {
    classification: 'componentOnly',
    ...{ today: activeState, at: activeState },
  })
  const chain = fakeRow('part', 'chain', 'Kette', 'bike.chain', { number: 1 })
  const center = ({ view, start }: EditorContext) => (
    <ReviewCenter view={view} inventory={view.items} onReview={start} />
  )
  const openLegacy = async () => {
    const editor = mount(<Page editor={center} />)
    fireEvent.click(
      await screen.findByRole('button', { name: t('workshop.review.conversion.reviewFor', { name: 'Kette alt' }) }),
    )
    return editor
  }
  const choose = (name: string) => fireEvent.click(within(screen.getByRole('dialog')).getByRole('radio', { name }))
  const preview = () =>
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: t('workshop.editor.review') }))

  it('converts an entry to a stored part exactly once, also after an unverified save', async () => {
    connect({ a: { rows: [bike, chain, legacy] } })
    const editor = await openLegacy()
    choose(t('workshop.review.conversion.convert'))
    preview()
    await screen.findByRole('button', { name: t('workshop.changes.preview.confirm') })
    back()
    editor.unmount()
    const unchanged = await reload()
    expect(persisted()).toEqual(['Tourenrad|active|-', 'Kette #1|stored|-', 'Kette alt|active|-'])
    expect(operations()).toEqual([])
    unchanged.unmount()

    const again = await openLegacy()
    choose(t('workshop.review.conversion.convert'))
    preview()
    await screen.findByRole('button', { name: t('workshop.changes.preview.confirm') })
    server.loseNextCommitResponse()
    await apply()
    fireEvent.click(await screen.findByRole('button', { name: t('workshop.changes.preview.retrySave') }))
    await waitFor(() => expect(server.operations()).toHaveLength(2))
    again.unmount()
    await reload()
    expect(persisted()).toEqual(['Tourenrad|active|-', 'Kette #1|stored|-', 'Kette alt #2|stored|-'])
    expect(
      screen.queryByRole('button', { name: t('workshop.review.conversion.reviewFor', { name: 'Kette alt' }) }),
    ).toBeNull()
  })

  it('rejects changes before the takeover and accepts them once it was confirmed', async () => {
    connect({ a: { rows: [bike], activated: false, zone: 'UTC' } })
    const both = (context: EditorContext) => (
      <>
        {center(context)}
        {partEditor()(context)}
        <button
          type="button"
          onClick={() => context.start([reviewChange('takeover', { kind: 'account' }, { zone: 'Europe/Berlin' })])}
        >
          Switch to the workshop history
        </button>
      </>
    )
    const editor = mount(<Page editor={both} />)
    await screen.findByRole('list', { name: 'Persisted' })
    type('Rim tape')
    set('Name', 'Road')
    review()
    expect(await screen.findByRole('alert')).toHaveTextContent('not kept in the workshop yet')
    expect(server.operations()).toEqual([])
    back()
    // The install switches accounts to the workshop history; the fake server takes the same request.
    fireEvent.click(screen.getByRole('button', { name: 'Switch to the workshop history' }))
    await apply()
    await waitFor(() => expect(screen.getByLabelText('Activated')).toHaveTextContent('true'))
    editor.unmount()
    const reloaded = await reload()
    expect(screen.getByLabelText('Activated')).toHaveTextContent('true')
    expect(persisted()).toEqual(['Tourenrad|active|-'])
    expect(operations()).toEqual(['takeover||Europe/Berlin'])
    reloaded.unmount()
  })

  it('keeps a conflicting opening balance blocked until one source was chosen, then links the entries', async () => {
    await i18n.changeLanguage('de')
    connect({ a: { rows: [bike, chain, legacy] } })
    const opening = {
      target: { kind: 'gear', id: 'legacy-chain' },
      at,
      estimated: false,
      source: 'manual',
      value: 300_000,
    }
    server.reportIssues(request =>
      request.changes.some(change => JSON.stringify(change.data).includes('"openingChoices"'))
        ? []
        : [
            {
              key: 'opening',
              code: 'conversionOpening',
              severity: 'blocking',
              target: { kind: 'gear', id: 'legacy-chain' },
              parameters: {
                source: { distance_m: opening },
                target: { distance_m: { ...opening, target: { kind: 'part', id: 'chain' }, value: 320_000 } },
              },
            },
          ],
    )
    const editor = await openLegacy()
    choose(t('workshop.review.conversion.link'))
    const dialog = within(screen.getByRole('dialog'))
    fireEvent.change(dialog.getByRole('combobox', { name: t('workshop.review.conversion.destination') }), {
      target: { value: 'chain' },
    })
    fireEvent.click(dialog.getByRole('checkbox', { name: t('workshop.review.conversion.sameIdentity') }))
    preview()
    const confirm = await screen.findByRole('button', { name: t('workshop.changes.preview.confirm') })
    expect(confirm).toBeDisabled()
    fireEvent.click(screen.getByRole('radio', { name: /Zielteil.*320/ }))
    // The editor stays open beneath the preview.
    const review = within(screen.getByRole('dialog', { name: t('workshop.editor.review') }))
    fireEvent.click(review.getByRole('button', { name: 'Änderungen prüfen' }))
    await waitFor(() =>
      expect(screen.getByRole('button', { name: t('workshop.changes.preview.confirm') })).toBeEnabled(),
    )
    expect(server.operations()).toEqual([])
    await apply()
    await waitFor(() => expect(server.operations()).toHaveLength(1))
    expect(screen.queryByRole('dialog')).toBeNull()
    editor.unmount()
    const reloaded = await reload()
    expect(persisted()).toEqual(['Tourenrad|active|-', 'Kette #1|stored|-'])
    expect(operations()).toEqual(['conversion|legacy-chain|link {"distance_m":"target"}'])
    reloaded.unmount()
  })
})

describe('account round trips', () => {
  it.each([
    ['with a new session', true],
    ['within the same session', false],
  ])('never shows the rows of the previous account after the account changed %s', async (_, newSession) => {
    connect({
      a: { rows: [fakeRow('part', 'one', 'Laufrad A', 'bike.wheel', { number: 1 })] },
      b: { rows: [fakeRow('part', 'two', 'Laufrad B', 'bike.wheel', { number: 1 })] },
    })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    // A new element each time, so that a rerender is not skipped.
    const tree = () => (
      <QueryClientProvider client={client}>
        <Page />
      </QueryClientProvider>
    )
    const view = render(tree())
    await screen.findByRole('list', { name: 'Persisted' })
    expect(persisted()).toEqual(['Laufrad A #1|stored|-'])
    const before = visible.length
    act(() => {
      owner.mockReturnValue('b')
      if (newSession) resetAuthSession()
      else view.rerender(tree())
    })
    await waitFor(() => expect(persisted()).toEqual(['Laufrad B #1|stored|-']))
    expect(visible.slice(before)).not.toContain('Laufrad A')
    expect(server.calls.filter(call => call.account === 'b').length).toBeGreaterThan(0)
    expect(operations()).toEqual([])
    view.unmount()
  })
})
