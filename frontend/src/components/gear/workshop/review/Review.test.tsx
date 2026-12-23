import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { WorkshopPreview, WorkshopView, WorkshopRow } from '@/api/workshop'
import { ReviewCenter } from './ReviewCenter'
import { ReviewImpact } from './ReviewImpact'
import type { ReviewChange } from './reviewTypes'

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

it('reads only the head of the inventory when the page passes the complete inventory', () => {
  const fetchNextPage = vi.fn()
  hooks.pages.mockReturnValue({ ...success(view({ items: [source] })), hasNextPage: true, fetchNextPage })
  const { unmount } = render(<ReviewCenter onReview={vi.fn()} inventory={[source, existing]} />)
  expect(hooks.pages).toHaveBeenCalledWith({ view: 'inventory', section: 'items', limit: 1 })
  expect(fetchNextPage).not.toHaveBeenCalled()
  unmount()
  // Without it, the center pages through the inventory itself.
  render(<ReviewCenter onReview={vi.fn()} />)
  expect(hooks.pages).toHaveBeenCalledWith({ view: 'inventory', section: 'items', limit: 200 })
  expect(fetchNextPage).toHaveBeenCalled()
})

it('says that nothing is open when the page passes the inventory and more pages exist', () => {
  hooks.pages.mockReturnValue({ ...success(view()), hasNextPage: true, fetchNextPage: vi.fn() })
  render(<ReviewCenter onReview={vi.fn()} inventory={[existing]} />)
  expect(screen.getByText('Keine offenen Prüffälle.')).toBeInTheDocument()
})

it('does not say that nothing is open while the page lists further cases', () => {
  hooks.pages.mockReturnValue(success(view()))
  const { rerender } = render(<ReviewCenter onReview={vi.fn()} />)
  expect(screen.getByText('Keine offenen Prüffälle.')).toBeInTheDocument()
  rerender(<ReviewCenter onReview={vi.fn()} moreCases />)
  expect(screen.queryByText('Keine offenen Prüffälle.')).toBeNull()
})
