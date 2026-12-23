import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type {
  WorkshopLegacyConflict,
  WorkshopPreview,
  WorkshopProposal,
  WorkshopView,
  WorkshopRow,
} from '@/api/workshop'
import { legacyPointHelp } from './legacyPoints'
import { ReviewCenter } from './ReviewCenter'
import { ReviewImpact } from './ReviewImpact'
import type { ReviewChange } from './reviewTypes'
import { i18n } from '@/i18n/i18n'

const hooks = vi.hoisted(() => ({ pages: vi.fn(), dismiss: vi.fn() }))
vi.mock('@/api/workshop', () => ({
  useWorkshopPages: hooks.pages,
  useDismissRestoreNotice: () => ({ mutate: hooks.dismiss, isPending: false, isError: false }),
}))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))
vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})

const at = '2026-03-29T10:00:00Z'
const gear = { kind: 'gear', id: 'legacy-chain' }
const part = { kind: 'part', id: 'real-chain' }
const state = { state: 'stored', active: false, free: true, reminders: false } as const
const fixture = {
  name: 'Test chain',
  typeKey: 'bike.chain',
  review: 'none',
  today: state,
  at: state,
  totals: {},
  lifetime: {},
}
const source = { ...fixture, target: gear, classification: 'componentOnly' } as const satisfies WorkshopRow
const existing = { ...fixture, target: part, number: 42 } satisfies WorkshopRow

function view(overrides: Partial<WorkshopView> = {}): WorkshopView {
  return {
    revision: '2',
    view: 'inventory',
    activated: true,
    now: at,
    zone: 'Europe/Berlin',
    asOf: at,
    range: {},
    mount: 'all',
    section: 'items',
    items: [],
    positions: [],
    operations: [],
    intervals: [],
    evidence: [],
    proposals: [],
    conflicts: [],
    legacyConflicts: [],
    counts: {
      audit: 0,
      events: 0,
      notices: 0,
      points: 0,
      items: 0,
      intervals: 0,
      operations: 0,
      evidence: 0,
      proposals: 0,
      conflicts: 0,
      legacyConflicts: 0,
    },
    ...overrides,
  }
}

const success = (page: WorkshopView) => ({ data: { pages: [page] }, isSuccess: true, isPending: false })
const changes: ReviewChange[] = [
  {
    kind: 'conversion',
    at,
    target: gear,
    data: {
      conversion: {
        action: 'link',
        partId: part.id,
        confirmIdentity: true,
        additionalActivities: ['already-confirmed'],
      },
    },
  },
]
function issue(code: string, parameters: Record<string, unknown> = {}) {
  return { key: code, code, target: gear, severity: 'blocking', parameters }
}
function preview(issues: WorkshopPreview['issues']): WorkshopPreview {
  return { revision: '2', digest: 'preview', impact: [], issues, operations: [] }
}

beforeEach(() => {
  hooks.pages.mockReset()
  hooks.dismiss.mockReset()
})

it('explains a restore that kept the history and closes the notice', () => {
  hooks.pages.mockReturnValue(
    success(
      view({
        restoreNotices: [
          {
            id: 'notice-1',
            reason: 'history_differs',
            exportedAt: '2026-02-01T08:00:00Z',
            recordedAt: at,
            details: { skipped: { gear: 2, workshop_operations: 10 } },
          },
          { id: 'notice-2', reason: 'incomplete_archive', recordedAt: at, details: { failed: 1, error: 'x' } },
        ],
      }),
    ),
  )
  render(<ReviewCenter onReview={vi.fn()} />)
  const section = screen.getByRole('heading', { name: 'Wiederherstellung aus einem Backup' }).closest('section')
  expect(section).toHaveTextContent(
    'Die vorhandene Historie wurde behalten, alles andere aus dem Backup wurde wiederhergestellt.',
  )
  expect(section).toHaveTextContent('12 Einträge aus dem Backup nicht übernommen')
  expect(section).toHaveTextContent('Werkstatthistorie aus dem Backup unvollständig')
  expect(section).toHaveTextContent('1 Eintrag ließ sich nicht übernehmen')
  // The technical cause stays out of the text.
  expect(section).not.toHaveTextContent(/\bx\b/)
  expect(screen.queryByText('Keine offenen Prüffälle.')).toBeNull()
  fireEvent.click(
    screen.getByRole('button', { name: 'Hinweis „Ausrüstung aus dem Backup nicht übernommen“ als erledigt markieren' }),
  )
  expect(hooks.dismiss).toHaveBeenCalledWith('notice-1')
})

it('shows the totals an automatic takeover compared, read-only', () => {
  const totals = {
    gear: 2,
    parts: 5,
    assignments: 3,
    activityAssignments: 40,
    swaps: 1,
    rotations: 0,
    members: 0,
    costs: 2,
    unknownCurrency: 0,
    amounts: { EUR: 12345 },
    gearUsage: { distance_m: 1500000 },
    partUsage: null,
  }
  hooks.pages.mockReturnValue(
    success(
      view({
        takenOverAt: at,
        takeover: {
          state: 'activated',
          reconciliation: { at, before: totals, after: { ...totals, parts: 6 }, conflicts: 2 },
        },
      }),
    ),
  )
  render(<ReviewCenter onReview={vi.fn()} />)
  const record = screen.getByText('Übernahmebericht').closest('details') as HTMLElement
  expect(within(record).getByText(/Automatisch übernommen/)).toBeInTheDocument()
  // What changed comes first and alone; the complete comparison stays behind its own switch.
  const [changed, complete] = within(record).getAllByRole('table')
  expect(within(changed).getAllByRole('rowheader')).toHaveLength(1)
  expect(within(complete).getByRole('rowheader', { name: 'Buchungen für Käufe und Service' })).toBeInTheDocument()
  expect(complete.closest('details')).not.toBe(record)
  expect(complete.closest('details')).toHaveTextContent('Eine Aktivität zählt bei jeder Ausrüstung und jedem Teil mit')
  const parts = within(changed).getByRole('row', { name: /Teilexemplare/ })
  expect(
    within(parts)
      .getAllByRole('cell')
      .map(cell => cell.textContent),
  ).toEqual(['5', '6'])
  expect(within(record).getByText('Alle 2 Fälle aus der Übernahme sind geklärt.')).toBeInTheDocument()
  expect(within(record).queryByRole('button')).toBeNull()
})

it('names what the takeover completed by itself', () => {
  const totals = {
    gear: 1,
    parts: 2,
    assignments: 0,
    activityAssignments: 0,
    swaps: 0,
    rotations: 1,
    members: 2,
    costs: 3,
    unknownCurrency: 0,
    amounts: { EUR: 100 },
    gearUsage: null,
    partUsage: null,
  }
  hooks.pages.mockReturnValue(
    success(
      view({
        takenOverAt: at,
        takeover: {
          state: 'activated',
          reconciliation: {
            at,
            before: { ...totals, unknownCurrency: 3 },
            after: totals,
            conflicts: 0,
            costs: { currency: 'EUR', currencyAmounts: 3, gearPayers: 1, stockPayers: 1 },
            templates: 2,
          },
        },
      }),
    ),
  )
  render(<ReviewCenter onReview={vi.fn()} />)
  const record = screen.getByText('Übernahmebericht').closest('details') as HTMLElement
  expect(record).toHaveTextContent('3 Beträge ohne Währung in EUR übernommen')
  expect(record).toHaveTextContent(
    '2 Buchungen (Käufe oder Services) der einzigen Ausrüstung des Teils oder dem Lager zugeordnet.',
  )
  expect(record).toHaveTextContent('2 Einträge haben die einzige passende Vorlage ihres Typs erhalten.')
})

it('shows report hours with the same precision in both columns', () => {
  const totals = {
    gear: 1,
    parts: 2,
    assignments: 0,
    activityAssignments: 0,
    swaps: 0,
    rotations: 1,
    members: 2,
    costs: 3,
    unknownCurrency: 0,
    amounts: { EUR: 100 },
    gearUsage: { moving_time_s: 1607 * 3600 },
    partUsage: null,
  }
  hooks.pages.mockReturnValue(
    success(
      view({
        takenOverAt: at,
        takeover: {
          state: 'activated',
          reconciliation: {
            at,
            before: { ...totals, unknownCurrency: 3 },
            after: { ...totals, gearUsage: { moving_time_s: 1682.4 * 3600 } },
            conflicts: 0,
            costs: { currency: 'EUR', currencyAmounts: 3, gearPayers: 1, stockPayers: 1 },
            templates: 2,
          },
        },
      }),
    ),
  )
  render(<ReviewCenter onReview={vi.fn()} />)
  const record = screen.getByText('Übernahmebericht').closest('details') as HTMLElement
  const row = within(within(record).getAllByRole('table')[0])
    .getAllByRole('rowheader')
    .find(header => /Bewegungszeit|moving time/i.test(header.textContent ?? ''))
    ?.closest('tr') as HTMLElement
  expect(
    within(row)
      .getAllByRole('cell')
      .map(cell => cell.textContent),
  ).toEqual([expect.stringMatching(/^1\.607,0\sStd\.$/), expect.stringMatching(/^1\.682,4\sStd\.$/)])
})

it('explains changed usage, fills and positions of the takeover and leaves out rows that stay at zero', () => {
  const totals = {
    gear: 1,
    parts: 3,
    assignments: 4,
    activityAssignments: 0,
    swaps: 0,
    rotations: 1,
    members: 2,
    costs: 0,
    unknownCurrency: 0,
    amounts: { EUR: 0 },
    gearUsage: null,
    partUsage: { distance_m: 3_000_000, moving_time_s: 0 },
  }
  hooks.pages.mockReturnValue(
    success(
      view({
        counts: { ...view().counts, legacyConflicts: 3 },
        takenOverAt: at,
        takeover: {
          state: 'activated',
          reconciliation: {
            at,
            before: totals,
            after: { ...totals, assignments: 0, partUsage: { distance_m: 2_121_400, moving_time_s: 0 } },
            conflicts: 0,
            explanations: [
              { scope: 'part', metric: 'distance_m', code: 'rotation_double_count_removed', delta: -980_100, count: 2 },
              { scope: 'part', metric: 'distance_m', code: 'recorded_usage_added', delta: 100_000, count: 1 },
              { scope: 'part', metric: 'distance_m', code: 'invalid_total_removed', delta: 1_500, count: 1 },
            ],
            fills: { count: 1, inAssembly: 1 },
            positions: { placed: 4, open: 3 },
          },
        },
      }),
    ),
  )
  render(<ReviewCenter onReview={vi.fn()} />)
  const record = screen.getByText('Übernahmebericht').closest('details') as HTMLElement
  const [, complete] = within(record).getAllByRole('table')
  const headers = within(complete)
    .getAllByRole('rowheader')
    .map(cell => cell.textContent)
  expect(headers).toContain('Datierte Montagen (alt)')
  expect(headers).not.toContain('Buchungen für Käufe und Service')
  expect(headers).not.toContain('Betrag in EUR')
  expect(headers.some(h => /Bewegungszeit/.test(h ?? ''))).toBe(false)
  expect(
    within(record).getByText(/^Rotation: doppelt gezählte Nutzung entfernt \(−980,1\skm, 2 Teile\)$/),
  ).toBeInTheDocument()
  expect(within(record).getByText(/^Erfasste Aktivitäten übernommen \(\+100,0\skm, 1 Teil\)$/)).toBeInTheDocument()
  expect(
    within(record).getByText(/^Ungültige Gesamtwerte durch erfasste Aktivitäten ersetzt \(\+1,5\skm, 1 Teil\)$/),
  ).toBeInTheDocument()
  expect(within(record).getByText('1 Füllung übernommen, 1 davon im Teil, Erstfüllung unbekannt.')).toBeInTheDocument()
  expect(within(record).getByText('4 Positionen zugeordnet.')).toBeInTheDocument()
  expect(within(record).getByText('3 Fälle aus deinen bisherigen Daten', { exact: false })).toBeInTheDocument()
})

it('groups history review cases by cause and opens bookings for amounts', () => {
  const amount = (id: string) => ({
    target: part,
    record: { kind: 'gear_components', id },
    code: 'cost_currency',
    subject: 'cost',
    action: 'booking',
    source: 'gear_components',
  })
  const page = view({
    items: [existing],
    legacyConflicts: [
      amount('a'),
      amount('b'),
      { ...amount('c'), code: 'future_code', subject: 'other', action: 'open' },
    ],
    counts: { ...view().counts, legacyConflicts: 3 },
  })
  hooks.pages.mockReturnValue(success(page))
  const history = vi.fn()
  render(<ReviewCenter onReview={vi.fn()} onHistory={history} />)
  const list = screen.getByText('Betrag ohne Währung').closest('li') as HTMLElement
  expect(list).toHaveTextContent('2 Einträge')
  expect(list).toHaveTextContent('Lege die Währung in der Buchung fest.')
  const bookings = within(list).getAllByRole('button', { name: 'Buchungen öffnen' })
  expect(bookings).toHaveLength(2)
  fireEvent.click(bookings[0])
  expect(history).toHaveBeenCalledWith('part', part.id)
  expect(screen.getByText('Historischer Nachweis muss geprüft werden')).toBeInTheDocument()
})

it.each([
  'activity_status_conflict',
  'invalid_location',
  'invalid_swap',
  'missing_counterpart',
  'missing_removal',
  'mount_conflict',
  'overlap',
  'parent_conflict',
  'parent_cycle',
  'slot_conflict',
  'swap_conflict',
  'unfit_place',
])('names and explains the review point %s', code => {
  expect(i18n.exists(`workshop.review.legacy.${code}`)).toBe(true)
  expect(legacyPointHelp(code, i18n.t)).toBeTruthy()
})

it('opens the bookings of the equipment a part is mounted on and names that equipment', () => {
  const mounted = { state: 'mounted', gearId: 'trail', active: true, free: false, reminders: true } as const
  const bike = { ...fixture, name: 'Trail bike', target: { kind: 'gear', id: 'trail' } } satisfies WorkshopRow
  const tyre = { ...fixture, name: 'Rear tyre', target: part, today: mounted, at: mounted } satisfies WorkshopRow
  hooks.pages.mockReturnValue(
    success(
      view({
        items: [bike, tyre],
        legacyConflicts: [
          {
            target: part,
            record: { kind: 'gear_components', id: 'tyre-purchase' },
            code: 'cost_date',
            subject: 'cost',
            action: 'booking',
            source: 'x',
          },
        ],
        counts: { ...view().counts, legacyConflicts: 1 },
      }),
    ),
  )
  const history = vi.fn()
  const bookings = vi.fn()
  render(<ReviewCenter onReview={vi.fn()} onHistory={history} onBookings={bookings} />)
  const row = screen.getByText('Rear tyre · Trail bike').closest('li') as HTMLElement
  fireEvent.click(within(row).getByRole('button', { name: 'Buchungen öffnen' }))
  expect(bookings).toHaveBeenCalledWith('trail', 'legacy:gear_components:tyre-purchase')
  expect(history).not.toHaveBeenCalled()
})

it('asks for an opening balance where the takeover found an invalid stored total', () => {
  hooks.pages.mockReturnValue(
    success(
      view({
        items: [existing],
        legacyConflicts: [
          {
            target: part,
            record: { kind: 'gear_components', id: part.id },
            code: 'invalid_total',
            subject: 'balance',
            action: 'opening',
            source: 'gear_components',
            metric: 'distance_m',
          },
        ],
        counts: { ...view().counts, legacyConflicts: 1 },
      }),
    ),
  )
  const review = vi.fn()
  render(<ReviewCenter onReview={review} />)
  const group = screen.getByText('Ungültiger Gesamtwert nicht übernommen').closest('li') as HTMLElement
  expect(group).toHaveTextContent('Bis du einen Anfangsstand erfasst, zählt nur die Nutzung aus deinen Aktivitäten.')
  expect(group).toHaveTextContent('Test chain · Distanz')
  fireEvent.click(within(group).getByRole('button', { name: 'Anfangsstand erfassen' }))
  const dialog = screen.getByRole('dialog')
  expect(within(dialog).getByRole('combobox')).toHaveValue('distance_m')
  fireEvent.change(within(dialog).getByLabelText('Beginn'), { target: { value: '2026-03-01' } })
  fireEvent.change(within(dialog).getByLabelText(/^Beginn: Uhrzeit/), { target: { value: '08:00' } })
  fireEvent.change(within(dialog).getByLabelText('Wert (km)'), { target: { value: '420' } })
  fireEvent.click(within(dialog).getByRole('button', { name: 'Änderungen prüfen' }))
  expect(review).toHaveBeenCalledWith(
    [
      expect.objectContaining({
        kind: 'opening',
        target: part,
        at: '2026-03-01T07:00:00.000Z',
        data: { balances: { distance_m: 420_000 }, estimated: false },
      }),
    ],
    expect.any(Function),
  )
  // The inputs stay until the change is saved, so that going back from the preview keeps them.
  expect(within(dialog).getByLabelText('Wert (km)')).toHaveValue('420')
  act(() => review.mock.lastCall?.[1]())
  expect(screen.queryByRole('dialog')).toBeNull()
})

it('asks to assign the positions of mounted parts in the parts list of the gear', () => {
  const bike = { ...fixture, name: 'Trail bike', target: { kind: 'gear', id: 'trail' } } satisfies WorkshopRow
  hooks.pages.mockReturnValue(
    success(
      view({
        items: [bike],
        legacyConflicts: [
          {
            target: bike.target,
            record: { kind: 'gear', id: 'trail' },
            code: 'positions_unresolved',
            subject: 'mount',
            action: 'positions',
            source: 'workshop',
          },
        ],
        counts: { ...view().counts, legacyConflicts: 1 },
      }),
    ),
  )
  const openGear = vi.fn()
  const { unmount } = render(<ReviewCenter onReview={vi.fn()} onGear={openGear} />)
  const group = screen.getByText('Positionen zuordnen').closest('li') as HTMLElement
  expect(group).toHaveTextContent('Einige montierte Teile haben noch keine Position.')
  fireEvent.click(within(group).getByRole('button', { name: 'Teileliste öffnen' }))
  expect(openGear).toHaveBeenCalledWith('trail')
  unmount()
  // A page that can filter the parts list opens it on the parts still without a position.
  const unplaced = vi.fn()
  render(<ReviewCenter onReview={vi.fn()} onGear={openGear} onUnplaced={unplaced} />)
  fireEvent.click(screen.getByRole('button', { name: 'Teileliste öffnen' }))
  expect(unplaced).toHaveBeenCalledWith('trail')
  expect(openGear).toHaveBeenCalledOnce()
})

it('offers the step the server names for a point next to its details', () => {
  const point = (id: string, rest: Pick<WorkshopLegacyConflict, 'code' | 'subject' | 'action'>) => ({
    target: part,
    record: { kind: 'gear_service_intervals', id },
    source: 'gear_service_intervals',
    ...rest,
  })
  hooks.pages.mockReturnValue(
    success(
      view({
        items: [existing],
        legacyConflicts: [
          point('wax', { code: 'invalid_service_interval', subject: 'service', action: 'service' }),
          point('state', { code: 'status_conflict', subject: 'status', action: 'status' }),
          point('order', { code: 'rotation_order_unresolved', subject: 'rotation', action: 'open' }),
        ],
        counts: { ...view().counts, legacyConflicts: 3 },
      }),
    ),
  )
  const openTask = vi.fn()
  const openPart = vi.fn()
  render(<ReviewCenter onReview={vi.fn()} onTask={openTask} onPart={openPart} />)
  const entry = (cause: string) => within(screen.getByText(cause).closest('li') as HTMLElement)
  fireEvent.click(entry('Wartungsintervall ungültig').getByRole('button', { name: 'Wartungsplan öffnen' }))
  expect(openTask).toHaveBeenCalledWith(undefined, 'legacy:wax')
  // Looking at the part is a step of its own and records nothing.
  fireEvent.click(entry('Widersprüchliche Statusangaben').getByRole('button', { name: 'Details öffnen' }))
  expect(openPart).toHaveBeenCalledWith(part.id)
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(entry('Reihenfolge der Rotation unklar').getAllByRole('button')).toHaveLength(1)
  fireEvent.click(entry('Widersprüchliche Statusangaben').getByRole('button', { name: 'Status korrigieren' }))
  expect(screen.getByRole('dialog')).toBeInTheDocument()
})

it('shows no takeover record for a switch started by hand', () => {
  hooks.pages.mockReturnValue(success(view({ takenOverAt: at, takeover: { state: 'activated' } })))
  render(<ReviewCenter onReview={vi.fn()} />)
  expect(screen.queryByText('Übernahmebericht')).toBeNull()
})

it('offers no manual switch to the workshop history', () => {
  // Accounts move to the workshop history automatically after the install.
  hooks.pages.mockReturnValue(success(view({ activated: false })))
  render(<ReviewCenter onReview={vi.fn()} />)
  expect(screen.queryAllByRole('textbox')).toEqual([])
  expect(screen.queryByRole('button')).toBeNull()
})

it('requires confirmed identity and selects the exact existing part number', () => {
  hooks.pages.mockReturnValue(
    success(
      view({ items: [source, existing, { ...existing, target: { kind: 'part', id: 'other-chain' }, number: 43 }] }),
    ),
  )
  const review = vi.fn()
  render(<ReviewCenter onReview={review} />)
  fireEvent.click(screen.getByRole('button', { name: 'Test chain prüfen' }))
  const dialog = within(screen.getByRole('dialog'))
  fireEvent.click(dialog.getByRole('radio', { name: 'Vorhandenem Teil zuordnen' }))
  fireEvent.change(dialog.getByRole('combobox', { name: 'Zielteil' }), { target: { value: part.id } })
  expect(dialog.getByRole('button', { name: 'Änderungen prüfen' })).toBeDisabled()
  fireEvent.click(dialog.getByRole('checkbox', { name: 'Beide Einträge bezeichnen dasselbe physische Teil.' }))
  fireEvent.click(dialog.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(review).toHaveBeenCalledWith(
    [
      expect.objectContaining({
        kind: 'conversion',
        target: gear,
        data: { conversion: { action: 'link', partId: part.id, confirmIdentity: true } },
      }),
    ],
    expect.any(Function),
  )
})

it('amends the existing batch with the selected duplicate-event decision', () => {
  const onAmend = vi.fn()
  const from = {
    record: { id: 'service-a', kind: 'operation' },
    target: gear,
    kind: 'service',
    at,
    hundredths: 4000,
    currency: 'EUR',
  }
  const to = { ...from, record: { id: 'service-b', kind: 'operation' }, target: part }
  render(
    <ReviewImpact
      changes={changes}
      preview={preview([issue('conversionDuplicateEvent', { conflict: { source: from, target: to } })])}
      onAmend={onAmend}
    />,
  )
  fireEvent.click(screen.getByRole('button', { name: 'Dasselbe Ereignis' }))
  expect(onAmend).toHaveBeenCalledWith([
    {
      ...changes[0],
      data: {
        conversion: {
          action: 'link',
          partId: part.id,
          confirmIdentity: true,
          additionalActivities: ['already-confirmed'],
          eventChoices: [{ source: from.record, target: to.record, decision: 'same' }],
        },
      },
    },
  ])
})

it('names both sides of a possible duplicate with their price, also without a currency', () => {
  const event = { target: gear, at, record: { id: 'a', kind: 'operation' } }
  const show = (from: object, to: object) => {
    const conflict = { source: { ...event, ...from }, target: { ...event, ...to, record: { id: 'b' } } }
    const { container, unmount } = render(
      <ReviewImpact
        changes={changes}
        preview={preview([issue('conversionDuplicateEvent', { conflict })])}
        onAmend={vi.fn()}
      />,
    )
    const text = container.textContent
    unmount()
    return text
  }
  const priced = show(
    { kind: 'posting', key: 'purchase', amount: '12.5', currency: 'EUR' },
    { kind: 'service', key: 'no-such-key', amount: '12.5' },
  )
  expect(priced).toMatch(/Kauf · .*12,50\s€/)
  expect(priced).toMatch(/Wartung · .*12,50 · Betrag ohne Währung/)
  const measured = show({ kind: 'measurement', key: 'no-such-key' }, { kind: 'service', key: 'wax', hundredths: 4000 })
  expect(measured).toMatch(/Messwert · /)
  expect(measured).toMatch(/Wachsen · .*40,00 · Betrag ohne Währung/)
  expect(priced + measured).not.toMatch(/purchase|posting|measurement|wax|no-such-key/)
})

it('shows types by their name and leaves a text the catalog does not know as written', () => {
  const bike = { ...source, target: { kind: 'gear', id: 'trail' }, name: 'Stadtrad', typeKey: 'bike' } as const
  const manual = { ...existing, name: 'Manual', typeKey: 'Eigenbau', review: 'pending_review' } as const
  hooks.pages.mockReturnValue(success(view({ items: [source, bike, manual] })))
  render(<ReviewCenter onReview={vi.fn()} />)
  expect(screen.getByText(/ · Kette$/)).toBeInTheDocument()
  expect(screen.getByText(/ · Fahrrad$/)).toBeInTheDocument()
  expect(screen.queryByText(/bike/)).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Test chain prüfen' }))
  expect(within(screen.getByRole('dialog')).getByText(/^Kette · /)).toBeInTheDocument()
})

it('names the role of converted assignments and links the activity only where it can be opened', () => {
  const converted = {
    ...preview([]),
    operations: [
      {
        kind: 'conversion',
        target: gear,
        data: {
          conversion: {
            action: 'link',
            sourceGearId: gear.id,
            sourceTypeKey: 'bike',
            partId: part.id,
            assignments: [{ activityId: 'ride', roleKey: 'primary' }],
          },
        },
      },
    ],
  } as unknown as Parameters<typeof ReviewImpact>[0]['preview']
  const onActivity = vi.fn()
  const { rerender } = render(<ReviewImpact preview={converted} />)
  expect(screen.getByText('Hauptausrüstung')).toBeInTheDocument()
  expect(screen.queryByText('Aktivität öffnen')).toBeNull()
  rerender(<ReviewImpact preview={converted} onActivity={onActivity} />)
  fireEvent.click(screen.getByText('Aktivität öffnen'))
  expect(onActivity).toHaveBeenCalledWith('ride')
})

it('names the suggested part that keeps a conversion from going on', () => {
  const issue = {
    key: 'proposal',
    code: 'conversionProposal',
    target: gear,
    severity: 'block',
    parameters: { id: 'suggested', name: 'Kassette 11-34' },
  }
  render(<ReviewImpact preview={preview([issue] as unknown as Parameters<typeof preview>[0])} />)
  const point = screen.getByRole('region', { name: 'Vorgeschlagenes Teil bestätigen oder verwerfen' })
  expect(within(point).getByText('Kassette 11-34')).toBeInTheDocument()
})

it('names a replaced mounting with dates in the format of the account', () => {
  const mount = { partId: part.id, gearId: 'bike', position: 'chain', start: at, end: '2026-04-02T08:30:00Z' }
  render(
    <ReviewImpact
      changes={changes}
      preview={preview([issue('conversionReplacedMount', { conflict: { mount } })])}
      zone="Europe/Berlin"
    />,
  )
  expect(screen.getByText(/29\.03\.2026, 12:00 – 02\.04\.2026, 10:30/)).toBeVisible()
})

it('compares contradictory opening balances and sends only the chosen source', () => {
  const onAmend = vi.fn()
  const opening = { target: gear, at, estimated: false, source: 'manual', value: 300_000 }
  render(
    <ReviewImpact
      changes={changes}
      preview={preview([
        issue('conversionOpening', {
          source: { distance_m: opening },
          target: { distance_m: { ...opening, target: part, value: 320_000 } },
        }),
      ])}
      onAmend={onAmend}
    />,
  )
  const submit = screen.getByRole('button', { name: 'Änderungen prüfen' })
  expect(submit).toBeDisabled()
  fireEvent.click(screen.getByRole('radio', { name: /Zielteil.*320/ }))
  fireEvent.click(submit)
  expect(onAmend).toHaveBeenCalledWith([
    expect.objectContaining({
      data: { conversion: expect.objectContaining({ openingChoices: { distance_m: 'target' } }) },
    }),
  ])
})

it('seeds a new part from the original equipment and makes no mounting claims for storage', () => {
  hooks.pages.mockReturnValue(success(view({ items: [source] })))
  const review = vi.fn()
  render(<ReviewCenter onReview={review} />)
  fireEvent.click(screen.getByRole('button', { name: 'Test chain prüfen' }))
  const dialog = within(screen.getByRole('dialog'))
  fireEvent.click(dialog.getByRole('radio', { name: 'Als Teil ins Lager übernehmen' }))
  fireEvent.click(dialog.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(review).toHaveBeenCalledWith(
    [
      expect.objectContaining({
        kind: 'create',
        target: { kind: 'part', localRef: 'converted-part' },
        data: { sourceGearId: gear.id },
      }),
      expect.objectContaining({
        kind: 'conversion',
        target: gear,
        data: { conversion: { action: 'convert', partId: 'converted-part' } },
      }),
    ],
    expect.any(Function),
  )
})

it('reads only the head of the inventory when the page passes the complete inventory', () => {
  const fetchNextPage = vi.fn()
  hooks.pages.mockReturnValue({ ...success(view({ items: [source] })), hasNextPage: true, fetchNextPage })
  const { unmount } = render(<ReviewCenter onReview={vi.fn()} inventory={[source, existing]} />)
  expect(hooks.pages).toHaveBeenCalledWith({ view: 'inventory', section: 'items', limit: 1 })
  expect(fetchNextPage).not.toHaveBeenCalled()
  unmount()
  // Without it, the center pages through the inventory itself.
  render(<ReviewCenter onReview={vi.fn()} />)
  expect(hooks.pages).toHaveBeenCalledWith({ view: 'inventory', section: 'items', detail: true, limit: 200 })
  expect(fetchNextPage).toHaveBeenCalled()
})

it('says that nothing is open when the page passes the inventory and more pages exist', () => {
  hooks.pages.mockReturnValue({ ...success(view()), hasNextPage: true, fetchNextPage: vi.fn() })
  render(<ReviewCenter onReview={vi.fn()} inventory={[existing]} />)
  expect(screen.getByText('Keine offenen Prüffälle.')).toBeInTheDocument()
})

it('asks for the part type of an import and names the equipment it belongs to', () => {
  const unclear = { state: 'unknown', active: false, free: false, reminders: true, presumedGearId: 'trail' } as const
  const bike = { ...fixture, target: { kind: 'gear', id: 'trail' }, name: 'Trail bike', typeKey: 'bike' }
  const proposal = {
    ...fixture,
    target: { kind: 'part', id: 'crank' },
    name: 'Alpha',
    typeKey: 'Kettenradgarnitur',
    review: 'pending_review',
    today: unclear,
    at: unclear,
  }
  hooks.pages.mockReturnValue({ data: { pages: [view()] }, isSuccess: true })
  render(<ReviewCenter view={view()} inventory={[bike, proposal]} onReview={vi.fn()} />)
  const row = screen.getByText('Alpha · Trail bike').closest('li') as HTMLElement
  expect(within(row).getByText('Unbekannte Teileart: „Kettenradgarnitur“')).toBeTruthy()
  // It is no document proposal, which could be approved with its recorded type.
  expect(screen.queryByRole('button', { name: 'Vorschlag zur Freigabe prüfen' })).toBeNull()
  fireEvent.click(within(row).getByRole('button', { name: 'Teileart wählen' }))
  expect(within(screen.getByRole('dialog')).getByText(/Danach steht das Teil bei Trail bike als unklar/)).toBeTruthy()
})

const proposal = {
  activityId: 'ride-1',
  gearId: 'trail',
  role: 'primary',
  title: 'Morgenrunde',
  source: 'import',
  proposedStart: '2026-03-01T08:00:00Z',
  startedAt: '2026-03-01T08:00:00Z',
  state: 'active',
  reason: 'unconfirmed',
  usage: { distance_m: 20_000, moving_time_s: 3600 },
  parts: 2,
} as const satisfies WorkshopProposal
const approval = (id: string) =>
  expect.objectContaining({
    kind: 'assignmentReview',
    target: { kind: 'gear', id: 'trail' },
    data: { review: { activityId: id, decision: 'approve' } },
  })

function showProposals(proposals: WorkshopProposal[]) {
  const bike = (id: string, name: string) => ({ ...fixture, name, typeKey: 'bike', target: { kind: 'gear', id } })
  hooks.pages.mockReturnValue(success(view({ proposals, counts: { ...view().counts, proposals: proposals.length } })))
  const review = vi.fn()
  render(
    <ReviewCenter
      view={view()}
      inventory={[bike('trail', 'Trail bike'), bike('road', 'Road bike')]}
      onReview={review}
    />,
  )
  return review
}

it('confirms the clear proposals of a period together and leaves the rest open', () => {
  const review = showProposals([
    proposal,
    { ...proposal, activityId: 'ride-2', title: 'Abendrunde', startedAt: '2026-03-05T08:00:00Z' },
    { ...proposal, activityId: 'ride-3', title: 'Doppelt', reason: 'ambiguous' },
    { ...proposal, activityId: 'ride-3', gearId: 'road', title: 'Doppelt', reason: 'ambiguous' },
    { ...proposal, activityId: 'ride-4', title: 'Unklar', state: 'unknown', reason: 'statusUnknown' },
  ])
  const group = within(screen.getByRole('heading', { name: 'Trail bike' }).closest('li') as HTMLElement)
  expect(group.getAllByRole('status')[0]).toHaveTextContent('2 von 4 Aktivitäten ausgewählt · 40,0 km · 2 Std.')
  expect(group.getByText('Mehrere Ausrüstungen kommen infrage, auch: Road bike')).toBeInTheDocument()
  expect(group.getByText('Für diesen Zeitpunkt ist kein Status der Ausrüstung bekannt.')).toBeInTheDocument()
  expect(group.getAllByText(/zählt auch für 2 Teile/)).toHaveLength(4)
  fireEvent.click(group.getByRole('button', { name: 'Auswahl zuordnen (2)' }))
  expect(review).toHaveBeenLastCalledWith([approval('ride-1'), approval('ride-2')])
  // An exception and a shorter period.
  fireEvent.change(group.getByLabelText('Von'), { target: { value: '2026-03-02' } })
  expect(group.getAllByRole('status')[0]).toHaveTextContent('1 von 1 Aktivität ausgewählt · 20,0 km')
  fireEvent.click(group.getByRole('checkbox', { name: /Abendrunde/ }))
  expect(group.getByRole('button', { name: 'Auswahl zuordnen (0)' })).toBeDisabled()
  expect(group.getByRole('button', { name: 'Auswahl zuordnen (0)' })).toHaveAccessibleDescription(
    'Wähle mindestens eine Aktivität aus.',
  )
})

it('names the role of gear next to the main gear and does not count it as an alternative', () => {
  showProposals([
    { ...proposal, reason: 'ambiguous' },
    { ...proposal, gearId: 'road', reason: 'ambiguous' },
    { ...proposal, gearId: 'shoes', role: 'worn' },
  ])
  expect(screen.getByText(/ · Getragen · /)).toBeInTheDocument()
  expect(screen.getByText('Mehrere Ausrüstungen kommen infrage, auch: Road bike')).toBeInTheDocument()
  expect(screen.queryByText(/Hauptausrüstung/)).not.toBeInTheDocument()
})

it('assigns an ambiguous activity only when it is chosen, and none without a valid status', () => {
  const review = showProposals([
    { ...proposal, reason: 'ambiguous' },
    { ...proposal, activityId: 'ride-4', title: 'Unklar', state: 'stored', reason: 'inactive' },
  ])
  expect(screen.getByRole('button', { name: 'Auswahl zuordnen (0)' })).toBeDisabled()
  fireEvent.click(screen.getByRole('checkbox', { name: 'Alle im Zeitraum auswählen' }))
  expect(screen.getByText(/^1 ausgewählte Aktivität lässt sich erst zuordnen/)).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Auswahl zuordnen (1)' }))
  expect(review).toHaveBeenLastCalledWith([approval('ride-1')])
  fireEvent.click(screen.getByRole('button', { name: 'Auswahl ablehnen (2)' }))
  expect(review.mock.lastCall?.[0]).toHaveLength(2)
})

it('corrects a status without assigning the activity unless asked to', () => {
  const review = showProposals([{ ...proposal, state: 'unknown', reason: 'statusUnknown' }])
  fireEvent.click(screen.getByRole('button', { name: 'Status korrigieren' }))
  const dialog = within(screen.getByRole('dialog', { name: 'Status korrigieren: Trail bike' }))
  fireEvent.click(dialog.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(review.mock.lastCall?.[0].map((change: ReviewChange) => change.kind)).toEqual(['status'])
  fireEvent.click(dialog.getByRole('checkbox', { name: 'Auch diese Aktivität der Ausrüstung zuordnen' }))
  fireEvent.click(dialog.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(review.mock.lastCall?.[0].map((change: ReviewChange) => change.kind)).toEqual(['status', 'assignmentReview'])
})

it('lists conflicting assignments with their activity and corrects the status from there', () => {
  const page = view({
    items: [{ ...source, target: { kind: 'gear', id: 'trail' }, name: 'Trail bike' }],
    conflicts: [{ activityId: 'ride-9', gearId: 'trail', state: 'stored', startedAt: at }],
  })
  hooks.pages.mockReturnValue(success({ ...page, counts: { ...page.counts, conflicts: 1 } }))
  const onActivity = vi.fn()
  const onReview = vi.fn()
  render(<ReviewCenter onReview={onReview} onActivity={onActivity} />)
  const entry = within(screen.getByRole('heading', { name: 'Widersprüchliche Zuordnungen' }).closest('section')!)
  expect(entry.getByText('Trail bike · Eingelagert')).toBeInTheDocument()
  fireEvent.click(entry.getByRole('button', { name: /29\.0?3\.2026/ }))
  expect(onActivity).toHaveBeenCalledExactlyOnceWith('ride-9')
  fireEvent.click(entry.getByRole('button', { name: 'Status korrigieren' }))
  const dialog = within(screen.getByRole('dialog', { name: 'Status korrigieren: Trail bike' }))
  fireEvent.click(dialog.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(onReview.mock.lastCall?.[0]).toEqual([
    expect.objectContaining({ kind: 'status', target: { kind: 'gear', id: 'trail' }, at, data: { state: 'active' } }),
  ])
})

it('offers to add the missing mounting of a review point under one name', () => {
  const unclear = { state: 'unknown', active: false, free: false, reminders: true, presumedGearId: 'trail' } as const
  const bike = { ...fixture, target: { kind: 'gear', id: 'trail' }, name: 'Trail bike', typeKey: 'bike' }
  hooks.pages.mockReturnValue(
    success(
      view({
        legacyConflicts: [
          {
            target: part,
            record: { kind: 'gear_components', id: 'x' },
            code: 'unconfirmed_mount',
            source: 'x',
            subject: 'mount',
            action: 'mount',
          },
        ],
        counts: { ...view().counts, legacyConflicts: 1 },
      }),
    ),
  )
  const openPart = vi.fn()
  // The page's rows carry the recorded layout; the head the center reads itself does not.
  const recorded = {
    ...bike,
    identity: {
      typeKey: 'bike',
      name: bike.name,
      definition: { template: { key: 'own', slots: [{ key: 'left-drive', componentType: 'bike.chain' }] } },
    },
  } as unknown as WorkshopRow
  render(
    <ReviewCenter
      view={view({ items: [bike] })}
      inventory={[recorded, { ...existing, today: unclear, at: unclear }]}
      onReview={vi.fn()}
      onPart={openPart}
    />,
  )
  fireEvent.click(screen.getByRole('button', { name: 'Details öffnen' }))
  expect(openPart).toHaveBeenCalledWith(part.id)
  fireEvent.click(screen.getByRole('button', { name: 'Montage nachtragen' }))
  const dialog = within(screen.getByRole('dialog', { name: 'Montage nachtragen: Test chain #42' }))
  expect(dialog.getByText(/^Vermutlich an Trail bike/)).toBeInTheDocument()
  expect(dialog.getByLabelText('Position')).toHaveValue('left-drive')
})

/** A bike with a chain in stock, and a rotation the takeover could not settle. */
function rotationPoint(code: string, point: Partial<WorkshopLegacyConflict> = {}, page: Partial<WorkshopView> = {}) {
  const bike = {
    ...fixture,
    target: { kind: 'gear', id: 'trail' },
    name: 'Trail bike',
    typeKey: 'bike',
    today: { ...state, state: 'active', active: true, free: false },
  } as const satisfies WorkshopRow
  const conflict: WorkshopLegacyConflict = {
    target: bike.target,
    record: { kind: 'chain_rotation_groups', id: 'old-group' },
    code,
    subject: 'rotation',
    action: 'rotation',
    source: 'chain_rotation_groups',
    rotation: {
      id: 'old-group',
      name: 'Summer chains',
      memberIds: [part.id],
      interval: { metric: 'distance_m', limit: 400_000 },
    },
    ...point,
  }
  hooks.pages.mockReturnValue(
    success(
      view({
        items: [bike, existing],
        legacyConflicts: [conflict],
        counts: { ...view().counts, legacyConflicts: 1 },
        ...page,
      }),
    ),
  )
  const onReview = vi.fn()
  render(<ReviewCenter onReview={onReview} />)
  return onReview
}

it('sets a rotation up again right at its open point', () => {
  const onReview = rotationPoint('rotation_position_unresolved')
  expect(screen.getByText('Summer chains · Trail bike')).toBeInTheDocument()
  expect(screen.getByText(/^Ketten im Wechsel/)).toHaveTextContent('Ketten im Wechsel: Test chain #42')
  fireEvent.click(screen.getByRole('button', { name: 'Rotationsgruppe anlegen' }))
  const dialog = within(screen.getByRole('dialog'))
  expect(dialog.getByLabelText('Gruppenname')).toHaveValue('Summer chains')
  expect(dialog.getByRole('checkbox', { name: /Test chain/ })).toBeChecked()
  expect(dialog.getByRole('checkbox', { name: 'Wechselgrenze festlegen' })).toBeChecked()
  const speeds = dialog.queryByRole('textbox', { name: /Gangzahl/ })
  if (speeds) fireEvent.change(speeds, { target: { value: '12' } })
  fireEvent.click(dialog.getByRole('button', { name: 'Änderungen prüfen' }))
  const [changes, committed] = onReview.mock.lastCall!
  expect(changes.at(-1)).toMatchObject({
    kind: 'rotation',
    target: { kind: 'gear', id: 'trail' },
    data: {
      rotation: {
        kind: 'create',
        group: {
          id: '',
          name: 'Summer chains',
          memberIds: [part.id],
          interval: { metric: 'distance_m', limit: 400_000 },
        },
      },
    },
  })
  expect(screen.getByRole('dialog')).toBeInTheDocument()
  act(() => committed())
  expect(screen.queryByRole('dialog')).toBeNull()
})

it('opens the rotation that was taken over with the chain it is missing', () => {
  rotationPoint(
    'rotation_membership_unresolved',
    {
      record: { kind: 'chain_rotation_members', id: 'member' },
      rotation: { id: 'old-group', name: 'Summer chains', memberIds: [part.id], partId: part.id },
    },
    {
      rotations: [
        {
          id: 'old-group',
          legacy: true,
          gearId: 'trail',
          position: 'chain',
          partType: 'bike.chain',
          name: 'Summer chains',
          memberIds: [],
          rows: [],
          canEnrollOccupant: false,
          paused: true,
        } as unknown as NonNullable<WorkshopView['rotations']>[number],
      ],
    },
  )
  expect(screen.getByText('Betrifft Test chain #42')).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Gruppe bearbeiten' }))
  expect(within(screen.getByRole('dialog')).getByRole('checkbox', { name: /Test chain/ })).toBeChecked()
})

it('dismisses a rotation point and records missing mountings of its chains', () => {
  const onReview = rotationPoint('rotation_history_incomplete', { action: 'open' })
  expect(screen.queryByRole('button', { name: /Gruppe bearbeiten|Rotationsgruppe anlegen/ })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Verwerfen' }))
  const [changes] = onReview.mock.lastCall!
  expect(changes).toEqual([
    expect.objectContaining({
      kind: 'rotation',
      target: { kind: 'gear', id: 'trail' },
      data: {
        rotation: {
          kind: 'dismiss',
          point: { kind: 'chain_rotation_groups', id: 'old-group', code: 'rotation_history_incomplete' },
        },
      },
    }),
  ])
  fireEvent.click(screen.getByRole('button', { name: 'Montage für Test chain #42 nachtragen' }))
  expect(screen.getByRole('dialog', { name: /Test chain/ })).toBeInTheDocument()
})

it('does not say that nothing is open while the page lists further cases', () => {
  hooks.pages.mockReturnValue(success(view()))
  const { rerender } = render(<ReviewCenter onReview={vi.fn()} />)
  expect(screen.getByText('Keine offenen Prüffälle.')).toBeInTheDocument()
  rerender(<ReviewCenter onReview={vi.fn()} moreCases />)
  expect(screen.queryByText('Keine offenen Prüffälle.')).toBeNull()
})
