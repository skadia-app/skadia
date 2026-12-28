import { fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type {
  WorkshopEvidence,
  WorkshopIdentity,
  WorkshopInterval,
  WorkshopIssue,
  WorkshopOperation,
  WorkshopTotals,
  WorkshopCostView,
} from '@/api/workshop'
import { intervalEvidence } from './historyModel'
import type { WorkshopHistoryProps } from './types'
import { WorkshopHistory } from './WorkshopHistory'
import { MemoryRouter, useLocation } from 'react-router-dom'
import type { ReactNode } from 'react'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useCurrentUserId: () => 'owner',
}))

vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})

const target = { kind: 'part', id: 'fill' }
const parent = { kind: 'part', id: 'wheel' }
const gear = { kind: 'gear', id: 'bicycle' }
const rows = [
  { target, name: 'Füllung', number: 12 },
  { target: parent, name: 'Laufrad' },
  { target: gear, name: 'Fahrrad' },
]
const instant = '2025-05-01T04:30:59.123456789Z'
const later = '2025-05-02T10:00:00Z'

function operation(patch: Partial<WorkshopOperation> = {}): WorkshopOperation {
  return {
    id: 'operation',
    kind: 'work',
    sequence: 10,
    order: 1,
    requestId: 'original-batch',
    version: 1,
    source: 'manual',
    target,
    at: instant,
    data: {
      actions: [{ kind: 'refill', partId: target.id, parentId: parent.id, volume: 35, unit: 'ml' }],
    },
    ...patch,
  }
}

/** The app's router; the text says which page it shows. */
function AppRouter({ children }: { children: ReactNode }) {
  return (
    <MemoryRouter>
      {children}
      <Page />
    </MemoryRouter>
  )
}
function Page() {
  return <output data-testid="page">{useLocation().pathname}</output>
}

function show(props: Partial<WorkshopHistoryProps>) {
  const onReview = vi.fn<WorkshopHistoryProps['onReview']>()
  const rendered = render(
    <WorkshopHistory rows={rows} zone="Europe/Berlin" view={{ now: later }} onReview={onReview} {...props} />,
    { wrapper: AppRouter },
  )
  return { ...rendered, onReview }
}

const dialog = () => within(screen.getByRole('dialog'))
const button = (name: string) => screen.getByRole('button', { name })
const confirm = () => dialog().getByRole('button', { name: 'Änderungen prüfen' })

describe('Workshop history', () => {
  it('lists each operation with an icon for its kind and the time in a column of its own', () => {
    const reading = operation({
      id: 'reading',
      requestId: 'reading-batch',
      kind: 'service',
      sequence: 12,
      data: { service: { point: { seriesId: 'series', value: 0.31 } } },
    })
    show({ operations: [operation(), reading], section: 'operations' })
    const item = (id: string) => document.querySelector<HTMLElement>(`[data-operation="${id}"]`) as HTMLElement
    const work = item('operation')
    const measure = item('reading')
    expect(work.querySelector('svg.lucide-wrench')).not.toBeNull()
    expect(measure.querySelector('svg.lucide-ruler')).not.toBeNull()
    const time = work.querySelector('time')
    expect(time).toHaveAttribute('datetime', instant)
    expect(time?.parentElement).toBe(work)
    expect(work.querySelectorAll('time')).toHaveLength(1)
  })

  it('leads from an entry to the state at its time, an earlier change and the costs', () => {
    const cost = operation({ id: 'cost', kind: 'cost', target: gear, data: {} })
    const onSnapshot = vi.fn()
    const onRetroactive = vi.fn()
    const onServiceCosts = vi.fn()
    show({
      operations: [cost],
      section: 'operations',
      historicalTarget: gear,
      onSnapshot,
      onRetroactive,
      onServiceCosts,
    })
    const entry = within(document.querySelector<HTMLElement>('[data-operation="cost"]')!.closest('li')!)
    fireEvent.click(entry.getByRole('button', { name: 'Ausstattung zu diesem Zeitpunkt zeigen' }))
    expect(onSnapshot).toHaveBeenCalledExactlyOnceWith(instant)
    fireEvent.click(entry.getByRole('button', { name: 'Nachtrag erfassen' }))
    expect(onRetroactive).toHaveBeenCalledExactlyOnceWith({ target: gear, at: instant, sourceOperation: cost })
    fireEvent.click(entry.getByRole('button', { name: 'Kosten' }))
    expect(onServiceCosts).toHaveBeenCalledExactlyOnceWith(cost)
  })

  it('says that a part, equipment or activity is unknown instead of showing a piece of its id', () => {
    const anchor = { activityId: '0b1f7c52-aaaa', boundary: 'end' as const }
    const at = (kind: string, id: string) => ({ target: { kind, id }, requestId: id, id: `at-${id}` })
    show({
      operations: [
        operation({ ...at('part', '1c2d3e4f-aaaa'), data: { anchor } }),
        operation({ ...at('gear', '5a6b7c8d-aaaa'), data: {} }),
      ],
      section: 'operations',
    })
    expect(screen.getByText('Unbekanntes Teil')).toBeVisible()
    expect(screen.getByText('Unbekannte Ausrüstung')).toBeVisible()
    expect(screen.getByRole('link', { name: 'Aktivität' })).toBeInTheDocument()
    expect(document.body.textContent).not.toMatch(/0b1f7c52|1c2d3e4f|5a6b7c8d/)
  })

  it('shows a reading with the name and unit of its series', () => {
    const reading = operation({
      kind: 'service',
      data: { service: { point: { seriesId: 'tread', value: 3.5 } } },
    })
    const measurementSeries = {
      tread: { key: 'tread', name: 'Profiltiefe', unit: 'mm', direction: 'decreasing' },
    } as const
    show({ operations: [reading], section: 'operations', measurementSeries })
    expect(screen.getByText('Profiltiefe · 3,5 mm')).toBeVisible()
  })

  it('names the values an edit changed', () => {
    const identity = (name: string, weightG: number) =>
      ({ name, weightG, typeKey: 'bike.chain', condition: 'new' }) as unknown as WorkshopIdentity
    const edit = operation({ kind: 'edit', data: { identity: identity('Neu', 250) } })
    const same = operation({ id: 'same', requestId: 'same', kind: 'edit', data: { identity: identity('Neu', 250) } })
    show({
      operations: [edit, same],
      section: 'operations',
      view: { now: later, priorIdentities: { operation: identity('Alt', 250), same: identity('Neu', 250) } },
    })
    const facts = document.querySelector('[data-operation="operation"]')
    expect(
      within(facts as HTMLElement)
        .getByText('Name')
        .closest('div'),
    ).toHaveTextContent('NameAlt→nachNeu')
    expect(facts).not.toHaveTextContent('Gewicht')
    expect(document.querySelector('[data-operation="same"]')).toHaveTextContent('Keine angezeigte Angabe geändert.')
  })

  it.each(['operations', 'audit'] as const)('keeps the surviving lever beside the pair replacement in %s', section => {
    const pair = { kind: 'part', id: 'pair' }
    const spare = { kind: 'part', id: 'spare' }
    const move = operation({
      kind: 'move',
      target: spare,
      data: {
        moves: [
          { partId: pair.id, gearId: gear.id, bikePosition: 'shift_lever_left', positionReason: 'pair' },
          { partId: spare.id, gearId: gear.id, bikePosition: 'shift_lever_right', positionReason: 'mount' },
        ],
      },
    })
    const exchanges = {
      operation: [{ gearId: gear.id, position: 'shift_lever_right', removedPartId: pair.id, mountedPartId: spare.id }],
    }
    show({
      rows: [...rows, { target: pair, name: 'Altes Set' }, { target: spare, name: 'Ersatz' }],
      section,
      [section]: [move],
      positionLabel: () => 'Schaltung rechts',
      view: { now: later, exchanges },
    })
    expect(screen.getByText('ersetzt durch').closest('li')).toHaveTextContent(/Altes Set.*Ersatz.*Schaltung rechts/)
    expect(screen.getByText('Schaltung links').closest('li')).toHaveTextContent(
      /Altes Set.*Paar.*Fahrrad.*Schaltung links/,
    )
    expect(screen.queryByText('Montiert an')).toBeNull()
  })

  it('shows a part moved between two places as one line from there to here', () => {
    const move = operation({
      kind: 'move',
      data: { moves: [{ partId: target.id, gearId: 'other', slot: 'front' }] },
    })
    const exchanges = {
      operation: [
        { gearId: gear.id, slot: 'rear', removedPartId: target.id },
        { gearId: 'other', slot: 'front', mountedPartId: target.id },
      ],
    }
    const view = { now: later, exchanges }
    const names = { rows: [...rows, { target: { kind: 'gear', id: 'other' }, name: 'Zweitrad' }] }
    const { unmount } = show({ ...names, operations: [move], section: 'operations', view })
    const line = () => screen.getByText('nach').closest('li')
    expect(line()).toHaveTextContent('Füllung #12Fahrradrear→nachZweitradfront')
    expect(document.body).not.toHaveTextContent('Ausgebaut')
    unmount()
    // The correction trail shows the same change the same way.
    show({ ...names, audit: [move], section: 'audit', view })
    expect(line()).toHaveTextContent('Fahrradrear→nachZweitradfront')
  })

  it('names each part and place of a move once without its former place', () => {
    show({
      operations: [operation({ kind: 'move', data: { moves: [{ partId: target.id, gearId: gear.id }] } })],
      section: 'operations',
    })
    expect(screen.getAllByText('Füllung #12')).toHaveLength(1)
    expect(screen.getAllByText('Fahrrad')).toHaveLength(1)
  })

  it('says what a cancellation took back, also when that entry is on a later page', () => {
    const cancel = operation({ id: 'cancel', kind: 'cancel', sequence: 20, supersedes: 'operation', data: {} })
    show({ audit: [cancel], section: 'audit', view: { now: later, cancelled: { cancel: operation() } } })
    expect(screen.getByText('Zurückgenommen').parentElement).toHaveTextContent('35 ml')
    expect(screen.getByText(/Zuletzt erfasste Einträge stehen oben/)).toBeVisible()
  })

  it('says what happened to a rotation group', () => {
    const rotation = (kind: string, group: object) =>
      operation({
        id: kind,
        requestId: kind,
        kind: 'rotation',
        target: gear,
        data: { rotation: { kind, group } } as unknown as WorkshopOperation['data'],
      })
    show({
      operations: [
        rotation('set', { id: 'g', name: 'Sommerketten', memberIds: [target.id] }),
        rotation('dissolve', { id: 'g' }),
      ],
      section: 'operations',
    })
    expect(screen.getByText('Gruppe geändert · Sommerketten')).toBeVisible()
    expect(screen.getByText('Ketten im Wechsel').parentElement).toHaveTextContent('Füllung')
    expect(screen.getByText('Gruppe aufgelöst')).toBeVisible()
  })

  it('keeps the original timestamp precision and can insert the corrected action before a distinct live same-instant operation', () => {
    const neighbor = operation({
      id: 'neighbor',
      sequence: 11,
      order: 2,
      kind: 'status',
      data: { state: 'stored' },
      requestId: 'other-batch',
    })
    const { onReview } = show({ operations: [operation(), neighbor] })
    const item = screen.getByText('35 ml').closest('[data-operation]') as HTMLElement
    fireEvent.click(within(item).getByRole('button', { name: 'Korrigieren' }))
    const count = dialog().getByLabelText('Menge in ml')
    fireEvent.change(count, { target: { value: '46' } })
    const order = dialog().getByRole('combobox', { name: 'Reihenfolge zur selben Uhrzeit' })
    expect(within(order).getAllByRole('option')).toHaveLength(2)
    fireEvent.change(order, { target: { value: 'neighbor' } })
    fireEvent.click(confirm())
    expect(onReview).toHaveBeenCalledOnce()
    expect(onReview.mock.calls[0][0]).toMatchObject([
      {
        kind: 'work',
        target,
        at: instant,
        beforeId: 'neighbor',
        supersedes: 'operation',
        data: { actions: [{ kind: 'refill', partId: target.id, parentId: parent.id, volume: 46, unit: 'ml' }] },
      },
    ])
    expect(dialog().getByLabelText('Menge in ml')).toHaveValue('46')
  })

  it('checks a corrected number of pieces against the size of the set and says why it cannot stand', () => {
    const set = { kind: 'part', id: 'spokes' }
    const spokes = { target: set, name: 'Speichen', typeKey: 'bike.spoke', attributes: { quantity: 32 } }
    const repair = operation({
      target: set,
      data: { actions: [{ kind: 'partialReplacement', partId: set.id, parentId: parent.id, count: 40 }] },
    })
    show({ rows: [...rows, spokes], operations: [repair] })
    fireEvent.click(screen.getByRole('button', { name: 'Korrigieren' }))
    const count = dialog().getByLabelText('Stückzahl')
    // What was recorded once stays possible, so a note can still be corrected.
    expect(confirm()).toBeEnabled()
    for (const amount of ['33', '32', '1.5', '']) {
      fireEvent.change(count, { target: { value: amount } })
      expect(dialog().getByRole('alert')).toHaveTextContent('unter der Satzgröße')
      expect(confirm()).toBeDisabled()
      expect(confirm()).toHaveAccessibleDescription(/unter der Satzgröße/)
    }
    fireEvent.change(count, { target: { value: '31' } })
    expect(dialog().queryByRole('alert')).toBeNull()
    expect(confirm()).toBeEnabled()
  })

  it('offers neither a correction nor a cancellation for an entry the server calls permanent', () => {
    show({ operations: [operation({ kind: 'merge', data: {}, final: true })] })
    expect(document.querySelector('[data-operation]')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Korrigieren' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Stornieren' })).toBeNull()
  })

  it('requires an explicit booking decision and supports cancelling a dependent operation in the same batch', () => {
    const initial = operation({
      data: {
        actions: [
          {
            kind: 'initialFill',
            partId: target.id,
            parentId: parent.id,
            volume: 90,
            unit: 'ml',
            postingIds: ['paid-fill'],
          },
        ],
      },
    })
    const follower = operation({ id: 'later-refill', at: later, sequence: 12, requestId: 'followup-batch' })
    const identity = operation({ id: 'identity', kind: 'create', sequence: 9, order: 0, data: {}, final: true })
    const costs: WorkshopCostView = {
      totals: [],
      relatedPurchases: [],
      issues: [],
      receipts: [],
      operations: {},
      receiptOperations: {},
      postings: [
        {
          id: 'paid-fill',
          kind: 'purchase',
          target,
          state: 'booked',
          amount: '20',
          currency: 'EUR',
          storage: true,
          at: instant,
        },
      ],
    }
    const { onReview } = show({ operations: [initial, follower, identity], costs })
    fireEvent.click(
      within(document.querySelector('[data-operation="operation"]') as HTMLElement).getByRole('button', {
        name: 'Stornieren',
      }),
    )
    expect(dialog().getByText('Nur zur Nachverfolgung')).toBeTruthy()
    expect(confirm()).toBeDisabled()
    expect(confirm()).toHaveAccessibleDescription('Entscheide, was mit jeder Buchung geschehen soll.')
    fireEvent.change(dialog().getByLabelText('Entscheidung zu diesem Vorgang'), { target: { value: 'cancel' } })
    fireEvent.change(dialog().getByRole('combobox', { name: /20,00/ }), { target: { value: 'reverse' } })
    fireEvent.click(confirm())
    expect(onReview.mock.calls[0][0]).toMatchObject([
      { kind: 'cancel', supersedes: 'operation', target },
      { kind: 'cancel', supersedes: 'later-refill', target },
      { kind: 'cost', target, data: { cost: { decision: { postingId: 'paid-fill', action: 'reverse' } } } },
    ])
  })

  it('says why a reading cannot be corrected while its series is cancelled with it', () => {
    const service = (id: string, sequence: number, data: object) =>
      operation({ id, sequence, kind: 'service', data: { service: data } })
    const series = service('tread', 10, {
      series: { name: 'Profiltiefe', unit: 'mm', direction: 'decreasing', start: instant },
    })
    const reading = service('reading', 11, { point: { seriesId: 'tread', value: 3.5 } })
    const careRecords = { tasks: [], series: [], events: [], points: [], operations: [series, reading], drifts: [] }
    show({ operations: [series, reading], section: 'operations', careRecords })
    const entry = document.querySelector<HTMLElement>('[data-operation="reading"]')!
    fireEvent.click(within(entry).getByRole('button', { name: /Korrigieren/ }))
    expect(confirm()).toBeEnabled()
    const value = dialog().getByRole('textbox', { name: /Messwert/ })
    fireEvent.change(value, { target: { value: '' } })
    expect(confirm()).toHaveAccessibleDescription('Gib den Messwert als Zahl an.')
    fireEvent.change(value, { target: { value: '3.5' } })
    const decision = dialog().getByLabelText('Entscheidung zu diesem Vorgang')
    fireEvent.change(decision, { target: { value: 'cancel' } })
    expect(confirm()).toBeDisabled()
    expect(confirm()).toHaveAccessibleDescription(/Dieser Messwert gehört zu „Profiltiefe“/)
    fireEvent.change(decision, { target: { value: '' } })
    expect(confirm()).toBeEnabled()
  })

  it('leaves the later service decision to the shared preview while showing the follower', () => {
    const swap = operation({
      kind: 'move',
      data: { moves: [{ partId: target.id }, { partId: parent.id, gearId: gear.id, slot: 'front' }] },
    })
    const follower = operation({
      id: 'later-service',
      kind: 'service',
      target: parent,
      at: later,
      sequence: 12,
      requestId: 'followup',
      data: { service: { event: { description: 'Spätere Wartung' } } },
    })
    const costs: WorkshopCostView = {
      totals: [],
      relatedPurchases: [],
      issues: [],
      receipts: [],
      operations: {},
      receiptOperations: {},
      postings: [],
    }
    const { onReview } = show({ operations: [swap, follower], costs })
    fireEvent.click(
      within(screen.getByText('Montagewechsel').closest('[data-operation]') as HTMLElement).getByRole('button', {
        name: 'Stornieren',
      }),
    )
    expect(dialog().getByText(/entscheidest du in der Vorschau/)).toBeTruthy()
    expect(confirm()).toBeEnabled()
    fireEvent.click(confirm())
    expect(onReview.mock.calls[0][0]).toMatchObject([{ kind: 'cancel', supersedes: swap.id }])
  })

  it('shows superseded and cancellation records as audit entries without mutation controls', () => {
    const old = operation()
    const active = operation({ id: 'updated', sequence: 20, supersedes: old.id })
    const cancelled = operation({ id: 'cancel', kind: 'cancel', sequence: 21, supersedes: old.id, data: {} })
    const onSectionChange = vi.fn()
    show({ operations: [active], audit: [old, cancelled], onSectionChange })
    fireEvent.click(button('Früheren Stand öffnen'))
    expect(onSectionChange).toHaveBeenCalledWith('audit')
    expect(screen.getByText(/Storno erfasst/)).toBeTruthy()
    expect(screen.queryByText('Korrigiert')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Korrigieren' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Stornieren' })).toBeNull()
  })

  it('groups only explicitly chosen drifted activity boundaries in a new review', () => {
    const second = operation({ id: 'second', sequence: 11, at: later, target: parent, order: 1 })
    const operations = [operation(), second]
    const issues: WorkshopIssue[] = operations.map((op, index) => ({
      key: op.id,
      code: 'activity_time_changed',
      target: op.target,
      severity: 'warning',
      parameters: {
        operationId: op.id,
        activityId: `ride-${index}`,
        boundary: index ? 'end' : 'start',
        at: op.at,
        current: '2025-05-03T08:30:12Z',
      },
    }))
    const { onReview } = show({ operations, anchorIssues: issues })
    fireEvent.click(button('Geänderte Aktivitätszeiten prüfen'))
    expect(confirm()).toBeDisabled()
    fireEvent.click(dialog().getAllByRole('checkbox')[1])
    fireEvent.click(confirm())
    expect(onReview.mock.calls[0][0]).toMatchObject([
      {
        supersedes: 'second',
        target: parent,
        at: '2025-05-03T08:30:12Z',
        data: { anchor: { activityId: 'ride-1', boundary: 'end' } },
      },
    ])
  })

  it('names a deleted activity as missing and lets its entry keep the recorded time', () => {
    const anchored = operation({
      data: { ...operation().data, anchor: { activityId: 'gone', boundary: 'end' } } as WorkshopOperation['data'],
    })
    const issue: WorkshopIssue = {
      key: 'gone',
      code: 'activity_time_changed',
      target,
      severity: 'warning',
      parameters: { operationId: anchored.id, activityId: 'gone', boundary: 'end', at: anchored.at, current: null },
    }
    const { onReview } = show({ operations: [anchored], anchorIssues: [issue] })
    const group = within(screen.getByRole('region', { name: 'Verknüpfte Aktivität fehlt' }))
    expect(screen.queryByText('Zeit der Aktivität geändert')).toBeNull()
    expect(group.queryByRole('link')).toBeNull()
    fireEvent.click(group.getByRole('button', { name: 'Zeitpunkt beibehalten' }))
    const [change] = onReview.mock.calls[0][0]
    expect(change).toMatchObject({ supersedes: anchored.id, at: anchored.at })
    expect(change.data).not.toHaveProperty('anchor.activityId')
    fireEvent.click(group.getByRole('button', { name: 'Korrigieren' }))
    expect(dialog().getByRole('button', { name: 'Änderungen prüfen' })).toBeTruthy()
  })

  it('opens an entry with a missing activity that is not loaded in this section', () => {
    const onOperationFocus = vi.fn()
    const issue: WorkshopIssue = {
      key: 'gone',
      code: 'activity_time_changed',
      target,
      severity: 'warning',
      parameters: { operationId: 'elsewhere', activityId: 'gone', boundary: 'start', at: instant },
    }
    show({ section: 'intervals', operations: [], intervals: [], anchorIssues: [issue], onOperationFocus })
    fireEvent.click(button('Eintrag ansehen'))
    expect(onOperationFocus).toHaveBeenCalledWith('elsewhere')
  })

  it('uses half-open mounting intervals and preserves the snapshot when widening only the detail', () => {
    const interval: WorkshopInterval = {
      partId: target.id,
      gearId: gear.id,
      start: instant,
      end: later,
      position: 'front',
      totals: {},
      visible: { start: '2025-05-02T00:00:00Z', end: later },
      continuesBefore: true,
      continuesAfter: false,
      atAsOf: true,
    }
    function reading(id: string, time: string): WorkshopEvidence {
      return {
        target,
        gearId: gear.id,
        activityId: id,
        sessionId: id,
        startedAt: time,
        suppressed: false,
        provisional: false,
        readings: {},
      }
    }
    const evidence = [
      reading('before-filter', instant),
      reading('within-filter', '2025-05-02T07:00:00Z'),
      reading('at-end', later),
    ]
    expect(intervalEvidence(evidence, interval, false).map(item => item.activityId)).toEqual(['within-filter'])
    expect(intervalEvidence(evidence, interval, true).map(item => item.activityId)).toEqual([
      'before-filter',
      'within-filter',
    ])
    const onIntervalSelect = vi.fn()
    const onSnapshot = vi.fn()
    show({ intervals: [interval], evidence, onIntervalSelect, onSnapshot })
    fireEvent.click(button('Abschnitt öffnen'))
    fireEvent.click(button('Ganzen Abschnitt zeigen'))
    expect(onIntervalSelect.mock.calls).toEqual([[{ interval, whole: false }], [{ interval, whole: true }]])
    expect(onSnapshot).not.toHaveBeenCalled()
  })

  it.each([
    { typeKey: 'bike.trigger', slot: 'custom-handle-position', end: later },
    { typeKey: 'bike.shift_brake_lever', slot: '', end: undefined },
  ])('specifies the side of a recorded $typeKey without changing its attachment', ({ typeKey, slot, end }) => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2025-06-02T10:00:00Z'))
    try {
      const precision = { partId: target.id, parentId: parent.id, start: instant, end, slot }
      const interval: WorkshopInterval = {
        partId: target.id,
        gearId: gear.id,
        start: '2025-05-01T10:00:00Z',
        end,
        position: slot,
        recorded: precision,
        visible: {},
        totals: {},
        continuesBefore: false,
        continuesAfter: false,
        atAsOf: false,
      }
      const { onReview } = show({
        view: { revision: 'mountings' },
        rows: [{ ...rows[0], typeKey }, ...rows.slice(1)],
        intervals: [interval],
      })
      fireEvent.click(button('Abschnitt öffnen'))
      fireEvent.click(button('Seite ergänzen'))
      const side = dialog().getByRole('combobox')
      expect(side).toHaveValue('')
      fireEvent.change(side, { target: { value: 'shift_lever_right' } })
      if (end) {
        expect(confirm()).toBeDisabled()
        const date = dialog().getByLabelText(/^(Side known from|Seite bekannt ab)$/)
        const time = dialog().getByLabelText(/Uhrzeit/)
        fireEvent.change(date, { target: { value: '2025-05-02' } })
        fireEvent.change(time, { target: { value: '12:00' } })
        expect(confirm()).toBeDisabled()
        fireEvent.click(dialog().getByRole('checkbox'))
      }
      fireEvent.click(confirm())
      expect(onReview).toHaveBeenCalledExactlyOnceWith(
        [
          {
            kind: 'mounting',
            target,
            at: end ? instant : '2025-06-02T10:00:00.000Z',
            data: {
              mounting: {
                start: instant,
                parentId: parent.id,
                until: end,
                slot,
                bikePosition: 'shift_lever_right',
                positionReason: 'precision',
              },
            },
          },
        ],
        expect.any(Function),
        'mountings',
      )
    } finally {
      vi.useRealTimers()
    }
  })

  it('lists mountings in a stable order with real bounds and marks the snapshot only when one is chosen', () => {
    const mounting = (partId: string, position: string, start: string): WorkshopInterval => ({
      partId,
      gearId: gear.id,
      start,
      position,
      totals: {},
      visible: { start: '2025-05-01T22:00:00Z', end: '2025-06-01T22:00:00Z' },
      continuesBefore: true,
      continuesAfter: true,
      atAsOf: true,
    })
    const intervals = [mounting(target.id, 'rear', instant), mounting(parent.id, 'front', '2025-04-01T08:00:00Z')]
    const labels: Record<string, string> = { front: 'Vorderrad', rear: 'Hinterrad' }
    const { rerender } = show({ intervals, positionLabel: key => labels[key] })
    const items = screen.getAllByRole('listitem')
    expect(items[0].textContent).toContain('Hinterrad')
    expect(items[1].textContent).toContain('Vorderrad')
    expect(items[0].textContent).not.toMatch(/Juni/)
    expect(items[0].textContent).toMatch(/2025 bis heute/)
    expect(screen.queryByText(/Am Stichtag/)).toBeNull()
    rerender(
      <WorkshopHistory
        rows={rows}
        zone="Europe/Berlin"
        view={{ now: later }}
        onReview={vi.fn()}
        intervals={intervals}
        snapshot="2025-05-10T10:00:00Z"
      />,
    )
    expect(screen.getAllByText('Am Stichtag montiert')).toHaveLength(2)
  })

  it('shows a transfer as one operation with references to both parts and its destination', () => {
    const transfer = operation({
      kind: 'move',
      data: { moves: [{ partId: target.id }, { partId: parent.id, gearId: gear.id, slot: 'front' }] },
    })
    const onTargetSelect = vi.fn()
    show({ operations: [transfer], onTargetSelect, positionLabel: () => 'Vorne' })
    expect(screen.getAllByText('Montagewechsel')).toHaveLength(1)
    expect(screen.getByText('Ausgebaut')).toBeTruthy()
    expect(screen.getByText('Vorne')).toBeTruthy()
    fireEvent.click(screen.getAllByRole('button', { name: 'Fahrrad' })[0])
    expect(onTargetSelect).toHaveBeenCalledWith(gear)
  })

  it('shows a replacement as one event with both parts, its readings and activities, and the entries in its details', () => {
    const chain = { kind: 'part', id: 'new-chain' }
    const batch = { requestId: 'swap', at: later }
    const swap = operation({
      ...batch,
      id: 'swap',
      kind: 'move',
      order: 2,
      supersedes: 'first-version',
      target: chain,
      data: { moves: [{ partId: target.id }, { partId: chain.id, gearId: gear.id, slot: 'chain' }] },
    })
    const created = operation({ ...batch, id: 'created', kind: 'create', target: chain, data: {}, final: true })
    const paid = operation({
      ...batch,
      id: 'paid',
      kind: 'cost',
      order: 3,
      target: chain,
      data: { cost: { posting: { kind: 'purchase', state: 'booked', amount: '30', currency: 'EUR' } } },
    })
    // The same instant alone does not make it the same change.
    const other = operation({ id: 'other', requestId: 'other', at: later, order: 4, kind: 'status', data: {} })
    const reading = (value: number) => ({ distance_m: { value, minimum: value, certainty: 'exact' } }) as WorkshopTotals
    show({
      section: 'operations',
      operations: [created, swap, paid, other],
      rows: [...rows, { target: chain, name: 'Neue Kette' }],
      positionLabel: () => 'Kette vorn',
      activityLabel: id => ({ 'ride-1': 'Morgenrunde', 'ride-2': 'Abendrunde' })[id],
      view: {
        now: later,
        exchanges: {
          swap: [
            {
              gearId: gear.id,
              slot: 'chain',
              removedPartId: target.id,
              mountedPartId: chain.id,
              removedSince: instant,
              removedTotals: reading(1_200_000),
              gearTotals: reading(5_400_000),
              before: { activityId: 'ride-1', startedAt: instant },
              after: { activityId: 'ride-2', startedAt: later },
            },
          ],
        },
      },
    })
    expect(document.querySelectorAll('[data-event]')).toHaveLength(2)
    const event = document.querySelector('[data-operation="swap"]')?.closest('[data-event]') as HTMLElement
    expect(within(event).getByText('Wechsel')).toBeTruthy()
    const text = event.textContent ?? ''
    expect(text).toMatch(/Füllung #12→ersetzt durchNeue Kette/)
    expect(text).toMatch(/seit 01\.05\.2025 · 1\.200/)
    expect(text).toMatch(/Gesamtstand Fahrrad · 5\.400/)
    expect(text).toMatch(/Letzte Aktivität davorMorgenrunde/)
    expect(text).toMatch(/Erste Aktivität danachAbendrunde/)
    expect(text).toContain('30,00')
    const details = event.querySelector('details') as HTMLElement
    expect(within(details).getByText('Korrigiert')).toBeTruthy()
    expect(within(details).getAllByText(/^\d\. Eintrag zu dieser Uhrzeit$/)).toHaveLength(3)
    expect(within(details).getAllByRole('button', { name: 'Stornieren' })).toHaveLength(2)
    details.remove()
    expect(event.textContent).not.toMatch(/zu dieser Uhrzeit|Korrigiert|Stornieren|Anlage/)
    // The activity opens inside the app, without loading the page again.
    fireEvent.click(within(event).getByRole('link', { name: 'Morgenrunde' }))
    expect(screen.getByTestId('page').textContent).toBe('/activities/ride-1')
  })

  it('keeps a corrected entry in the event it was recorded with and opens the event for a linked entry', () => {
    const work = operation({ requestId: 'correction', supersedes: 'first' })
    const cost = operation({ id: 'cost', kind: 'cost', data: {} })
    show({
      section: 'operations',
      operations: [work, cost],
      view: { now: later, batches: { operation: 'original-batch' } },
      focusId: 'cost',
    })
    expect(document.querySelectorAll('[data-event]')).toHaveLength(1)
    expect(document.querySelector('[data-event] details')).toHaveAttribute('open')
    expect(document.querySelector('[data-operation="cost"]')).toHaveFocus()
  })

  it('names the mounted part that stays in the inventory when its mounting is cancelled', () => {
    const swap = operation({
      kind: 'move',
      data: { moves: [{ partId: target.id }, { partId: parent.id, gearId: gear.id, slot: 'front' }] },
    })
    show({ operations: [swap], section: 'operations' })
    fireEvent.click(button('Stornieren'))
    expect(dialog().getByText(/^„Laufrad“ bleibt in deinem Bestand/)).toBeTruthy()
    expect(dialog().queryByText(/^„Füllung/)).toBeNull()
  })

  it('lists maintenance taken over from older records among the operations, by time and filter', () => {
    const carried = (id: string, at: string) => ({
      id,
      target,
      at,
      order: 0,
      legacy: true,
      description: `Dichtmilch ${id}`,
    })
    const early = carried('early', '2025-04-01T08:00:00Z')
    const late = carried('late', '2025-06-01T08:00:00Z')
    const move = operation({ id: 'move', kind: 'move', data: { moves: [{ partId: target.id, parentId: parent.id }] } })
    const { rerender } = show({ operations: [move], legacyServices: [early, late], section: 'operations' })
    const list = document.querySelector('[data-operation="move"]')?.parentElement as HTMLElement
    const entries = [...list.children].map(
      item => item.getAttribute('data-operation') ?? item.getAttribute('data-service'),
    )
    expect(entries).toEqual(['late', 'move', 'early'])
    expect(screen.getByText('Dichtmilch late')).toBeTruthy()
    expect(document.querySelector('[data-service="late"] svg.lucide-wrench')).not.toBeNull()
    expect(screen.queryByText('Keine Vorgänge in dieser Auswahl.')).toBeNull()

    // An older page of operations may still hold entries after the taken-over maintenance.
    const props = {
      rows,
      zone: 'Europe/Berlin',
      view: { now: later },
      onReview: vi.fn(),
      section: 'operations' as const,
    }
    rerender(
      <WorkshopHistory {...props} operations={[move]} legacyServices={[early, late]} hasMore={{ operations: true }} />,
    )
    expect(document.querySelector('[data-service="late"]')).not.toBeNull()
    expect(document.querySelector('[data-service="early"]')).toBeNull()

    rerender(<WorkshopHistory {...props} operations={[move]} legacyServices={[early, late]} />)
    fireEvent.change(screen.getByLabelText('Vorgangsart'), { target: { value: 'mounts' } })
    expect(document.querySelector('[data-service]')).toBeNull()
    fireEvent.change(screen.getByLabelText('Vorgangsart'), { target: { value: 'wear' } })
    expect(document.querySelectorAll('[data-service]')).toHaveLength(2)
    expect(document.querySelector('[data-operation="move"]')).toBeNull()
  })

  it('says there are no operations when neither operations nor taken-over maintenance exist', () => {
    show({ operations: [], legacyServices: [], section: 'operations' })
    expect(screen.getByText('Keine Vorgänge in dieser Auswahl.')).toBeTruthy()
  })
  it('names the cause of each entry under review and the action that resolves it', () => {
    const onLegacyConflict = vi.fn()
    const undated = {
      target,
      record: { kind: 'gear_components', id: target.id },
      code: 'cost_date',
      subject: 'cost',
      action: 'booking',
      source: 'gear_components',
    }
    const unplaced = {
      target: gear,
      record: { kind: 'gear', id: gear.id },
      code: 'positions_unresolved',
      subject: 'mount',
      action: 'positions',
      source: 'workshop',
    }
    const unclear = {
      target,
      record: { kind: 'gear_components', id: target.id },
      code: 'mount_conflict',
      subject: 'mount',
      action: 'mount',
      source: 'x',
    }
    show({ section: 'intervals', intervals: [], legacyConflicts: [undated, unplaced, unclear], onLegacyConflict })
    expect(screen.queryByText('Ein Historieneintrag muss geprüft werden.')).toBeNull()
    expect(screen.getByText('Buchung ohne Datum')).toBeInTheDocument()
    expect(screen.getByText(/Für diese Buchungen fehlt ein Datum/)).toBeInTheDocument()
    expect(screen.getByText('Positionen zuordnen')).toBeInTheDocument()
    expect(screen.getByText(/Ordne sie in der Teileliste zu/)).toBeInTheDocument()
    expect(screen.getByText('Widersprüchliche Montagenachweise')).toBeInTheDocument()
    fireEvent.click(button('Buchungen öffnen'))
    fireEvent.click(button('Teileliste öffnen'))
    fireEvent.click(button('Unter „Zuordnungen prüfen“ klären'))
    expect(onLegacyConflict.mock.calls.map(([conflict]) => conflict.code)).toEqual([
      'cost_date',
      'positions_unresolved',
      'mount_conflict',
    ])
  })
  it('names the metric of an invalid total taken over as unknown', () => {
    const onLegacyConflict = vi.fn()
    const invalid = {
      target,
      record: { kind: 'gear_components', id: target.id },
      code: 'invalid_total',
      subject: 'balance',
      action: 'opening',
      source: 'gear_components',
      metric: 'distance_m' as const,
    }
    show({ section: 'intervals', intervals: [], legacyConflicts: [invalid], onLegacyConflict })
    const entry = screen.getByText('Ungültiger Gesamtwert nicht übernommen').closest('li') as HTMLElement
    expect(entry).toHaveTextContent('Distanz')
    expect(entry).toHaveTextContent('Bis du einen Anfangsstand erfasst')
    fireEvent.click(button('Unter „Zuordnungen prüfen“ klären'))
    expect(onLegacyConflict).toHaveBeenCalledWith(invalid)
  })
})
