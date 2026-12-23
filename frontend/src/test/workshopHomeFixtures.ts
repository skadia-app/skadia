import type {
  WorkshopOperation,
  WorkshopRow,
  WorkshopStatus,
  WorkshopTakeoverState,
  WorkshopView,
  Notice,
  ServiceEvent,
} from '@/api/workshop'
import { countNotices } from './noticeCounts'

// Synthetic accounts for the workshop home tests. The fake answers the
// workshop endpoint like the server does: it filters by kind, category,
// status and search first, counts the matches and then applies the limit.

export interface HomeAccount {
  activated: boolean
  rows: (WorkshopRow & { categories?: string[] })[]
  notices: (Notice & { categories?: string[] })[]
  operations: WorkshopOperation[]
  /** Service entries, newest first like the server lists them. */
  events?: ServiceEvent[]
  takeover?: WorkshopTakeoverState
  /** Counts of what the account has besides the lists above, such as open proposals. */
  counts?: Partial<WorkshopView['counts']>
}

export function row(
  kind: 'gear' | 'part',
  id: string,
  name: string,
  extra: Partial<WorkshopRow> & { categories?: string[]; state?: WorkshopStatus } = {},
): WorkshopRow & { categories?: string[] } {
  const where = { state: extra.state ?? 'active', free: kind === 'part', active: true, reminders: true }
  return {
    target: { kind, id },
    name,
    typeKey: kind === 'gear' ? 'bike' : 'tire',
    scope: kind === 'gear' ? 'bike' : undefined,
    review: 'none',
    today: where,
    at: where,
    totals: { distance_m: { value: 1200000 } as never },
    lifetime: {},
    categories: kind === 'gear' ? [extra.scope ?? 'bike'] : undefined,
    ...extra,
  }
}

export function notice(id: string, name: string, extra: Partial<Notice> & { categories?: string[] } = {}) {
  return {
    id,
    kind: 'task' as const,
    name,
    target: { kind: 'gear', id: 'trail' },
    gearId: 'trail',
    gearName: 'Trail bike',
    state: 'overdue' as const,
    categories: ['bike'],
    ...extra,
  }
}

export function serviceEvent(
  id: string,
  at: string,
  target: { kind: string; id: string },
  extra: Partial<ServiceEvent> = {},
) {
  return { id, at, order: 1, target, ...extra } satisfies ServiceEvent
}

export function op(id: string, kind: string, at: string, target = { kind: 'gear', id: 'trail' }): WorkshopOperation {
  return { id, kind, at, requestId: id, sequence: 1, order: 1, version: 1, source: 'manual', target, data: null }
}

export function workshopResponse(account: HomeAccount, path: string): WorkshopView {
  const query = new URLSearchParams(path.split('?')[1] ?? '')
  const limit = Number(query.get('limit') ?? 50)
  const category = query.get('category')
  const section = query.get('section') ?? 'items'
  const view = {
    revision: 'r1',
    zone: 'UTC',
    activated: account.activated,
    now: '2026-03-02T10:00:00Z',
    asOf: '2026-03-02T10:00:00Z',
    range: {},
    view: query.get('view') ?? 'inventory',
    section,
    mount: 'all',
    items: [] as WorkshopRow[],
    positions: [],
    intervals: [],
    operations: [] as WorkshopOperation[],
    evidence: [],
    proposals: null,
    conflicts: [],
    legacyConflicts: [],
    rotations: [],
    counts: { ...account.counts },
    takeover: account.takeover,
  } as unknown as WorkshopView
  if (section === 'notices') {
    const matching = account.notices.filter(n => !category || n.categories?.includes(category))
    view.notices = {
      counts: countNotices(matching),
      first: matching[0],
      matches: matching.length,
      rows: matching.slice(0, limit),
    }
  } else if (section === 'events') {
    view.events = (account.events ?? []).slice(0, limit)
    view.counts.events = account.events?.length ?? 0
  } else if (query.get('view') === 'equipment') {
    view.gear = account.rows.find(r => r.target.kind === 'gear' && r.target.id === query.get('gear'))
  } else if (query.get('view') === 'part') {
    view.items = account.rows.filter(r => r.target.kind === 'part' && r.target.id === query.get('part'))
  } else if (section === 'operations') {
    const ordered = query.get('order') === 'desc' ? [...account.operations].reverse() : account.operations
    view.operations = ordered.slice(0, limit)
    view.counts.operations = ordered.length
  } else {
    const search = query.get('search')?.toLowerCase()
    const matching = account.rows.filter(
      r =>
        (!query.get('kind') || r.target.kind === query.get('kind')) &&
        (!category || r.categories?.includes(category)) &&
        (!query.get('status') ||
          (query.get('status') === 'available' ? r.today.free : r.today.state === query.get('status'))) &&
        (!search || r.name.toLowerCase().includes(search)),
    )
    view.items = matching.slice(0, limit)
    view.counts.items = matching.length
  }
  return view
}
