import { fireEvent, render, screen, within } from '@testing-library/react'
import type { ReactNode } from 'react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type {
  WorkshopEvidence,
  WorkshopInterval,
  WorkshopOperation,
  WorkshopQuery,
  WorkshopRow,
  WorkshopView,
} from '@/api/workshop'
import { useWorkshopSelection } from '../selection'
import type { StartReview } from '../WorkshopConfirmation'
import { useWorkshopLinks } from '../workshopLinks'
import { HistoryPanel } from './HistoryPanel'
import { intervalQuery } from './useHistorySections'

const { records, load, retry, schemaSubscriptions } = vi.hoisted(() => ({
  records: vi.fn(),
  load: vi.fn(),
  retry: vi.fn(),
  schemaSubscriptions: vi.fn(),
}))
vi.mock('../useRecords', () => ({
  useRecords: records,
  nameOf: (row: { name: string }) => row.name,
  lookup: (rows: { target: { kind: string; id: string } }[], t?: { kind: string; id: string }) =>
    t ? rows.find(row => row.target.kind === t.kind && row.target.id === t.id) : undefined,
}))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))
vi.mock('../Timeline', () => ({
  Timeline: (props: {
    groupOf?: unknown
    view: { intervals: unknown[] }
    renderList: (intervals: unknown[]) => ReactNode
  }) => (
    <div data-testid="history-chart" data-grouped={!!props.groupOf}>
      {props.renderList(props.view.intervals)}
    </div>
  ),
}))
vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  const { useEffect } = await import('react')
  return {
    ...(await importOriginal<typeof import('@/lib/gearSchema')>()),
    useGearSchema: () => {
      useEffect(() => {
        schemaSubscriptions()
      }, [])
      return gearSchema
    },
  }
})

const target = { kind: 'part', id: 'chain' }
const first = '2025-01-01'
const last = '2025-01-31'
const filters = `from=${first}&through=${last}`
const focusId = 'c166eed2-00b1-42b9-a2e4-e6e3da83c478'
const operation: WorkshopOperation = {
  id: focusId,
  requestId: 'original',
  kind: 'status',
  at: '2024-12-01T10:00:00Z',
  order: 1,
  sequence: 14,
  source: 'manual',
  version: 1,
  target,
  data: { state: 'stored' },
}
const interval: WorkshopInterval = {
  partId: target.id,
  gearId: 'bike',
  position: 'front',
  start: '2024-12-01T10:00:00Z',
  end: '2025-02-01T10:00:00Z',
  atAsOf: false,
  totals: {},
  visible: { start: '2025-01-01T00:00:00Z', end: '2025-02-01T00:00:00Z' },
  continuesBefore: true,
  continuesAfter: true,
}

function response(query: WorkshopQuery, overrides: Partial<WorkshopView> = {}) {
  return {
    revision: query.from ? 'range' : 'complete',
    zone: 'Europe/Berlin',
    intervals: [],
    operations: [],
    evidence: [],
    audit: [],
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
    range: query.from ? { start: '2025-01-01T00:00:00Z', end: '2025-02-01T00:00:00Z' } : {},
    now: '2025-02-03T10:00:00Z',
    asOf: '2025-02-03T10:00:00Z',
    ...overrides,
  }
}

function result(view?: Partial<WorkshopView>, extra = {}) {
  return { view, load, retry, more: false, pending: false, failed: false, loadingMore: false, ...extra }
}

function Page({ start, account, rows = [] }: { start: StartReview; account?: boolean; rows?: WorkshopRow[] }) {
  const links = useWorkshopLinks('bike')
  const selection = useWorkshopSelection('Europe/Berlin', new Date('2025-02-03'))
  const { search } = useLocation()
  return (
    <>
      <p data-testid="route-query">{search}</p>
      <HistoryPanel
        gearId={account ? undefined : 'bike'}
        rows={rows}
        selection={selection}
        links={links}
        zone="Europe/Berlin"
        start={start}
        onRetroactive={vi.fn()}
      />
    </>
  )
}

function show(query: string, page: { account?: boolean; rows?: WorkshopRow[] } = {}) {
  const start = vi.fn<StartReview>()
  const rendered = render(
    <MemoryRouter initialEntries={[`/gear/bike?tab=history&${query}`]}>
      <Page start={start} {...page} />
    </MemoryRouter>,
  )
  return { ...rendered, start }
}

beforeEach(() => {
  load.mockClear()
  retry.mockClear()
  schemaSubscriptions.mockClear()
  records.mockReset()
  records.mockImplementation((query: WorkshopQuery, enabled) => result(enabled ? response(query) : undefined))
})

describe('History route', () => {
  it('pins an effective operation linked outside the active period without changing the route dates', () => {
    records.mockImplementation((query: WorkshopQuery, enabled) =>
      !enabled
        ? result()
        : result(
            response(query, {
              operations: query.section === 'operations' && !query.from ? [operation] : [],
            }),
          ),
    )
    show(`${filters}&focus=${focusId}`)
    expect(screen.getByText('Der verknüpfte Vorgang liegt außerhalb des gewählten Zeitraums.')).toBeTruthy()
    expect(screen.getByText('Statuswechsel').closest('[data-operation]')).toHaveFocus()
    expect(screen.getByTestId('route-query').textContent).toContain(filters)
  })

  it('opens a superseded deep link in the read-only correction trail', () => {
    records.mockImplementation((query: WorkshopQuery, enabled) =>
      !enabled
        ? result()
        : result(
            response(query, {
              audit: query.section === 'audit' && !query.from ? [operation] : [],
            }),
          ),
    )
    show(`${filters}&focus=${focusId}`)
    expect(screen.getByRole('button', { name: 'Korrekturverlauf' })).toHaveAttribute('aria-current', 'page')
    expect(screen.getByText('Statuswechsel').closest('[data-operation]')).toHaveFocus()
    expect(screen.queryByRole('button', { name: 'Korrigieren' })).toBeNull()
  })

  it('finishes the effective lookup before switching a linked record to the correction trail', () => {
    const loadEffective = vi.fn()
    records.mockImplementation((query: WorkshopQuery, enabled) => {
      if (!enabled) return result()
      if (query.section === 'operations' && !query.from)
        return result(response(query), { more: true, load: loadEffective })
      return result(response(query, { audit: query.section === 'audit' ? [operation] : [] }))
    })
    show(`${filters}&focus=${focusId}`)
    expect(screen.getByRole('button', { name: 'Vorgänge' })).toHaveAttribute('aria-current', 'page')
    expect(loadEffective).toHaveBeenCalled()
    expect(screen.getByText('Verknüpfter Vorgang wird gesucht…')).toBeTruthy()
  })

  it('stops deep-link paging at a failure and retries only the failed lookup', () => {
    const loadEffective = vi.fn()
    const retryEffective = vi.fn()
    const retryAudit = vi.fn()
    records.mockImplementation((query: WorkshopQuery, enabled) => {
      if (!enabled) return result()
      if (query.section === 'operations' && !query.from)
        return result(response(query), { more: true, failed: true, load: loadEffective, retry: retryEffective })
      if (query.section === 'audit' && !query.from) return result(response(query), { retry: retryAudit })
      return result(response(query))
    })
    show(`${filters}&focus=${focusId}`)
    expect(loadEffective).not.toHaveBeenCalled()
    fireEvent.click(within(screen.getByRole('alert')).getByRole('button'))
    expect(retryEffective).toHaveBeenCalledOnce()
    expect(retryAudit).not.toHaveBeenCalled()
  })

  it.each([
    ['2025-01-01T01:00:00+01:00', false],
    ['2025-02-01T01:00:00+01:00', true],
  ])('uses inclusive start and exclusive end for a pinned record at %s', (at, outside) => {
    records.mockImplementation((query: WorkshopQuery, enabled) =>
      !enabled
        ? result()
        : result(
            response(query, {
              operations: query.section === 'operations' && !query.from ? [{ ...operation, at }] : [],
            }),
          ),
    )
    show(`${filters}&focus=${focusId}`)
    expect(!!screen.queryByText('Der verknüpfte Vorgang liegt außerhalb des gewählten Zeitraums.')).toBe(outside)
  })

  it('does not duplicate a focused operation already present in the selected page', () => {
    records.mockImplementation((query: WorkshopQuery, enabled) =>
      !enabled ? result() : result(response(query, { operations: query.section === 'operations' ? [operation] : [] })),
    )
    show(`${filters}&focus=${focusId}`)
    expect(screen.getAllByText('Statuswechsel')).toHaveLength(1)
    expect(screen.queryByText('Der verknüpfte Vorgang liegt außerhalb des gewählten Zeitraums.')).toBeNull()
  })

  it('loads exact interval evidence with independently widened bounds while leaving the route selection intact', () => {
    records.mockImplementation((query: WorkshopQuery, enabled) =>
      !enabled
        ? result()
        : result(
            response(query, {
              intervals: query.section === 'intervals' ? [interval] : [],
            }),
          ),
    )
    show(filters)
    fireEvent.click(screen.getByRole('button', { name: 'Abschnitt öffnen' }))
    const scoped = intervalQuery({ interval, whole: false }, { from: first, through: last, activity: 'ride' })
    expect(records).toHaveBeenCalledWith(scoped, true)
    expect(scoped).toMatchObject({
      interval: interval.start,
      part: target.id,
      gear: 'bike',
      from: first,
      through: last,
    })
    expect(scoped.activity).toBeUndefined()
    fireEvent.click(screen.getByRole('button', { name: 'Ganzen Abschnitt zeigen' }))
    expect(records).toHaveBeenCalledWith(intervalQuery({ interval, whole: true }, { from: first, through: last }), true)
    expect(screen.getByTestId('route-query').textContent).toContain(filters)
  })

  it('chooses the reference date in the history without touching the period', () => {
    show('from=2025-01-01&through=2025-01-31')
    fireEvent.click(screen.getByRole('button', { name: /^(Ausstattung an einem Stichtag|Equipment on a date)$/ }))
    const dialog = within(screen.getByRole('dialog'))
    fireEvent.change(dialog.getByLabelText(/^(Stichtag|Snapshot date)$/), { target: { value: '2025-01-20' } })
    fireEvent.click(dialog.getByRole('button', { name: /^(Anwenden|Apply)$/ }))
    const query = new URLSearchParams(screen.getByTestId('route-query').textContent ?? '')
    expect(Object.fromEntries(query)).toMatchObject({ from: '2025-01-01', through: '2025-01-31', asOf: '2025-01-20' })
    // From here on the page above the tabs names the day.
    expect(screen.queryByRole('button', { name: /Stichtag|Equipment on/ })).toBeNull()
  })

  it('shows the mounting chart without opening it first and hands it the assembly grouping', () => {
    records.mockImplementation((query: WorkshopQuery, enabled) =>
      !enabled ? result() : result(response(query, { intervals: query.section === 'intervals' ? [interval] : [] })),
    )
    show(filters)
    expect(screen.getByTestId('history-chart')).toHaveAttribute('data-grouped', 'true')
  })

  it('reuses the panel schema when opening and returning to the mounting history', () => {
    records.mockImplementation((query: WorkshopQuery, enabled) =>
      !enabled ? result() : result(response(query, { intervals: query.section === 'intervals' ? [interval] : [] })),
    )
    show(`${filters}&history=operations`)
    expect(screen.queryByTestId('history-chart')).toBeNull()
    const subscriptions = schemaSubscriptions.mock.calls.length
    expect(subscriptions).toBeGreaterThan(0)
    fireEvent.click(screen.getByRole('button', { name: 'Montageverlauf' }))
    expect(screen.getByTestId('history-chart')).toHaveAttribute('data-grouped', 'true')
    fireEvent.click(screen.getByRole('button', { name: 'Vorgänge' }))
    fireEvent.click(screen.getByRole('button', { name: 'Montageverlauf' }))
    expect(screen.getByTestId('history-chart')).toBeTruthy()
    expect(schemaSubscriptions).toHaveBeenCalledTimes(subscriptions)
  })

  it('says once that there are no mounting intervals instead of adding an empty chart', () => {
    show(filters)
    expect(screen.queryByTestId('history-chart')).toBeNull()
    expect(screen.getByText('Keine Montageabschnitte in dieser Auswahl.')).toBeTruthy()
  })

  it('keeps already loaded operations visible on a later-page failure and retries that section', () => {
    records.mockImplementation((query: WorkshopQuery, enabled) =>
      !enabled
        ? result()
        : query.section === 'operations'
          ? result(response(query, { operations: [operation] }), { more: true, failed: true })
          : result(response(query)),
    )
    show(`${filters}&history=operations`)
    expect(screen.getByText('Statuswechsel')).toBeTruthy()
    const alert = screen.getByRole('alert')
    fireEvent.click(within(alert).getByRole('button'))
    expect(retry).toHaveBeenCalledOnce()
  })

  it('starts review against the revision of the completed operation context', () => {
    records.mockImplementation((query: WorkshopQuery, enabled) =>
      !enabled
        ? result()
        : result(
            response(query, {
              operations: query.section === 'operations' ? [operation] : [],
            }),
          ),
    )
    const { start } = show(`${filters}&history=operations`)
    fireEvent.click(screen.getByRole('button', { name: 'Korrigieren' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Änderungen prüfen' }))
    expect(start).toHaveBeenCalledWith(
      [expect.objectContaining({ kind: 'status', supersedes: operation.id, at: operation.at })],
      expect.any(Function),
      'complete',
    )
  })

  it('names parts outside the selection from the inventory and anchored activities by their titles', () => {
    const stored = { kind: 'part', id: 'stored-chain' }
    const moved: WorkshopOperation = {
      ...operation,
      kind: 'move',
      target: stored,
      data: { moves: [{ partId: stored.id }], anchor: { activityId: 'ride-1', boundary: 'start' } },
    }
    records.mockImplementation((query: WorkshopQuery, enabled) => {
      if (!enabled) return result()
      if (query.view === 'inventory')
        return result(response(query, { items: [{ target: stored, name: 'Chain A', number: 12 } as WorkshopRow] }))
      return result(
        response(query, {
          operations: query.section === 'operations' ? [moved] : [],
          activityTitles: query.section === 'operations' ? { 'ride-1': 'Morning loop' } : undefined,
        }),
      )
    })
    show(`${filters}&history=operations`)
    expect(records).toHaveBeenCalledWith({ view: 'inventory', mount: 'all' }, true, true)
    expect(screen.getAllByRole('button', { name: 'Chain A #12' }).length).toBeGreaterThan(0)
    expect(screen.getByRole('button', { name: 'Morning loop' })).toBeTruthy()
    expect(screen.queryByText(/Teil stored-c|Aktivität ride-1/)).toBeNull()
  })

  it('asks the account for equipment or a part instead of claiming that activities are missing', () => {
    const rows = [
      { target: { kind: 'gear', id: 'bike' }, name: 'Tour' },
      { target, name: 'Kette', number: 4 },
    ] as WorkshopRow[]
    show('history=evidence', { account: true, rows })
    const choice = screen.getByLabelText('Wessen Aktivitäten möchtest du sehen?')
    expect(screen.queryByText('Keine Aktivitätsnachweise in dieser Auswahl.')).toBeNull()
    expect(records).not.toHaveBeenCalledWith(expect.objectContaining({ section: 'evidence' }), true)
    fireEvent.change(choice, { target: { value: 'part:chain' } })
    expect(records).toHaveBeenCalledWith(
      expect.objectContaining({ section: 'evidence', part: 'chain', gear: undefined }),
      true,
    )
    expect(screen.getByText('Keine Aktivitätsnachweise in dieser Auswahl.')).toBeTruthy()
  })

  it('names the activities of evidence rows by their titles and an untitled one as such', () => {
    const row = (activityId: string, activityTitle?: string): WorkshopEvidence => ({
      target,
      gearId: 'bike',
      activityId,
      activityTitle,
      sessionId: activityId,
      startedAt: '2025-01-10T08:00:00Z',
      suppressed: false,
      provisional: false,
      readings: {},
    })
    records.mockImplementation((query: WorkshopQuery, enabled) =>
      !enabled
        ? result()
        : result(
            response(query, {
              evidence: query.section === 'evidence' ? [row('ride-1', 'Morning loop'), row('ride-2')] : [],
            }),
          ),
    )
    show(`${filters}&history=evidence`)
    expect(screen.getByRole('button', { name: 'Morning loop' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Aktivität' })).toBeTruthy()
    expect(records).not.toHaveBeenCalledWith({ view: 'inventory', mount: 'all' }, true, true)
  })

  it('lists activities newest first like the operations', () => {
    records.mockImplementation((query: WorkshopQuery) => result(response(query)))
    show(`history=evidence&${filters}`)
    expect(records.mock.calls.map(([query]) => query).find(query => query.section === 'evidence').order).toBe('desc')
  })
})
