/**
 * Stateful test double for the workshop API (`GET /gear/workshop`,
 * `POST /gear/workshop/preview`, `POST /gear/workshop/commit`).
 *
 * It exists so editor tests can confirm a batch through the real preview and
 * commit components and then load the view again from the persisted state.
 * It is NOT a reimplementation of the backend replay. Limits:
 *
 * - Row state is derived from the batch only for these kinds: `create`,
 *   `edit`, `move` (including descendants following their parent's
 *   equipment), `status`, `opening` (sets the lifetime distance and similar
 *   counters), `takeover`, `conversion` (the source equipment row disappears
 *   for `link` and `convert`) and `catalog`. Every other kind (`work`,
 *   `service`, `share`, ...) is only appended to the operation log, so tests
 *   can prove it was recorded once but not what it does to counters, fills or
 *   costs. Usage totals, time zones, impact reports and issues are not computed.
 * - Mirrored from the real handler: a stale revision answers 409 on preview
 *   and commit, a commit is replayed by its request id (same body and digest
 *   returns the stored receipt, a different body or digest answers 409),
 *   changes other than `takeover` are rejected with 422 before the takeover,
 *   and a missing digest answers 422.
 * - `reportIssues` lets a test inject preview issues; a blocking issue makes
 *   the commit answer 422.
 * - Listing supports `search` (name), `gear` (parts mounted below it), `part`,
 *   `section=items|operations`, `limit` and `cursor`. `asOf` shows the master
 *   data in force then, but today's places. `mount`, ranges and the other
 *   filters are accepted and ignored.
 * - Maintenance (`records` of the seed) is only listed, never derived from a
 *   batch: `section=events|points` follow `from` and `through` by their UTC
 *   day, `section=evidence|notices` do not. All of them, like the seeded
 *   operations and anchor issues, follow `gear` and `part`; `view=costs`
 *   returns the seeded bookings whatever the target.
 *
 * Anything these limits cannot show has to be proven by a run against the
 * real API.
 */
import { ApiError } from '@/api/client'
import type {
  Notice,
  ServiceEvent,
  ServicePoint,
  WorkshopCommitRequest,
  WorkshopCostView,
  WorkshopCounter,
  WorkshopEvidence,
  WorkshopIssue,
  WorkshopLocation,
  WorkshopMetric,
  WorkshopOperation,
  WorkshopPreview,
  WorkshopQuery,
  WorkshopRequest,
  WorkshopResult,
  WorkshopRow,
  WorkshopTarget,
  WorkshopView,
} from '@/api/workshop'
import type { PersonalCatalog } from '@/lib/gearSchema'
import { countNotices } from './noticeCounts'

/** Maintenance and bookings the account starts with. */
interface FakeRecords {
  operations?: WorkshopOperation[]
  events?: ServiceEvent[]
  points?: ServicePoint[]
  evidence?: WorkshopEvidence[]
  notices?: Notice[]
  anchorIssues?: WorkshopIssue[]
  costs?: WorkshopCostView
}

export interface FakeAccountSeed {
  rows?: WorkshopRow[]
  records?: FakeRecords
  activated?: boolean
  zone?: string
  catalog?: PersonalCatalog
  revision?: number
}

interface Receipt {
  hash: string
  digest: string
  result: WorkshopResult
}

type Details = Pick<WorkshopRow, 'name' | 'typeKey' | 'brand' | 'model' | 'attributes' | 'identity'>
const detailsOf = ({ name, typeKey, brand, model, attributes, identity }: WorkshopRow): Details => ({
  name,
  typeKey,
  brand,
  model,
  attributes,
  identity,
})

interface Account {
  rows: WorkshopRow[]
  /** Every edited version of the master data by entry, in order of effect; the first one always counted. */
  versions: Map<string, { at: number; details: Details }[]>
  operations: WorkshopOperation[]
  records: FakeRecords
  receipts: Map<string, Receipt>
  activated: boolean
  zone: string
  takenOverAt?: string
  catalog?: PersonalCatalog
  revision: number
}

interface FakeCall {
  account: string
  method: string
  path: string
  body?: unknown
}

interface CallOptions {
  method?: string
  body?: unknown
  signal?: AbortSignal
}

const root = '/gear/workshop'
const now = '2026-03-19T13:00:00Z'

const evidence = { value: 0, minimum: 0, missing: 0, conflicts: 0, provisional: false }
function fakeCounter(value: number): WorkshopCounter {
  return {
    value,
    minimum: value,
    unattributed: 0,
    source: 'opening',
    complete: true,
    certainty: 'exact',
    historyGap: false,
    missingReadings: 0,
    conflict: false,
    estimated: false,
    provisional: false,
    before: evidence,
    after: { ...evidence, value, minimum: value },
  }
}

const storedLocation: WorkshopLocation = { state: 'stored', free: true, active: false, reminders: false }
const activeLocation: WorkshopLocation = { state: 'active', free: false, active: true, reminders: true }

export function fakeRow(
  kind: 'gear' | 'part',
  id: string,
  name: string,
  typeKey: string,
  overrides: Partial<WorkshopRow> = {},
): WorkshopRow {
  const location = kind === 'gear' ? activeLocation : storedLocation
  const target = { kind, id }
  return {
    target,
    name,
    typeKey,
    review: 'confirmed',
    today: location,
    at: location,
    totals: {},
    lifetime: {},
    identity: { name, typeKey, definition: { target, typeKey } },
    ...overrides,
  } as WorkshopRow
}

function canonical(value: unknown): string {
  if (Array.isArray(value)) return `[${value.map(canonical).join(',')}]`
  if (value && typeof value === 'object')
    return `{${Object.entries(value)
      .filter(([, v]) => v !== undefined)
      .sort(([a], [b]) => (a < b ? -1 : 1))
      .map(([k, v]) => `${JSON.stringify(k)}:${canonical(v)}`)
      .join(',')}}`
  return JSON.stringify(value) ?? 'null'
}

function hash(text: string) {
  let h = 0x811c9dc5
  for (let i = 0; i < text.length; i++) h = Math.imul(h ^ text.charCodeAt(i), 0x01000193) >>> 0
  return h.toString(16).padStart(8, '0')
}

function conflict() {
  return new ApiError(409, 'workshop_changed', { error: 'workshop_changed' })
}
function invalid(reason: string) {
  return new ApiError(422, 'workshop_invalid', { error: 'workshop_invalid', details: { reason } })
}

export function createWorkshopServer(seeds: Record<string, FakeAccountSeed>, account: () => string) {
  const accounts = new Map<string, Account>(
    Object.entries(seeds).map(([name, seed]) => [
      name,
      {
        rows: structuredClone(seed.rows ?? []),
        versions: new Map(),
        operations: structuredClone(seed.records?.operations ?? []),
        records: structuredClone(seed.records ?? {}),
        receipts: new Map(),
        activated: seed.activated ?? true,
        zone: seed.zone ?? 'Europe/Berlin',
        catalog: seed.catalog,
        revision: seed.revision ?? 1,
      },
    ]),
  )
  const calls: FakeCall[] = []
  let lostResponses = 0
  let findIssues: (request: WorkshopRequest) => WorkshopIssue[] = () => []

  const current = () => {
    const found = accounts.get(account())
    if (!found) throw new ApiError(401, 'Unauthorized')
    return found
  }
  const find = (state: Account, target: { kind: string; id?: string }) =>
    state.rows.find(row => row.target.kind === target.kind && row.target.id === target.id)

  function refsFor(request: WorkshopRequest) {
    const refs = new Map<string, WorkshopTarget>()
    for (const change of request.changes) {
      const ref = change.target.localRef
      if (ref)
        refs.set(ref, { kind: change.target.kind, id: `${change.target.kind}-${request.requestId.slice(0, 8)}-${ref}` })
    }
    return refs
  }

  function normalize(state: Account, request: WorkshopRequest, refs: Map<string, WorkshopTarget>) {
    return request.changes.map((change, index): WorkshopOperation => {
      const target = change.target.localRef
        ? refs.get(change.target.localRef)!
        : { kind: change.target.kind, id: change.target.id ?? '' }
      return {
        id: `${request.requestId}:${change.order}`,
        requestId: request.requestId,
        sequence: state.operations.length + index + 1,
        at: change.at,
        order: change.order,
        kind: change.kind,
        version: 1,
        source: 'manual',
        target,
        data: change.data as WorkshopOperation['data'],
        supersedes: change.supersedes,
        beforeId: change.beforeId,
      }
    })
  }

  const bodyHash = (request: WorkshopRequest) =>
    hash(
      canonical({
        requestId: request.requestId,
        revision: request.revision,
        changes: request.changes,
        decisions: request.decisions,
      }),
    )
  const digestOf = (state: Account, request: WorkshopRequest) => `digest-${state.revision}-${bodyHash(request)}`

  function guard(state: Account, request: WorkshopRequest) {
    if (request.revision !== String(state.revision)) throw conflict()
    let activated = state.activated
    for (const change of request.changes) {
      if (change.kind === 'takeover') activated = true
      else if (!activated) throw invalid('not_active')
    }
  }

  function place(state: Account) {
    // A part that sits below another part is on the same equipment.
    for (let pass = 0; pass < state.rows.length; pass++)
      for (const row of state.rows) {
        const parent = row.today.parentId && state.rows.find(r => r.target.id === row.today.parentId)
        if (parent && row.today.gearId !== parent.today.gearId) {
          row.today = { ...row.today, gearId: parent.today.gearId }
          row.at = row.today
        }
      }
  }

  function makeRow(target: WorkshopTarget, source: Partial<WorkshopRow['identity']>, at: string, number: number) {
    const row = fakeRow(target.kind as 'gear' | 'part', target.id, source?.name ?? '', source?.typeKey ?? '', {
      number: target.kind === 'part' ? number : undefined,
      brand: source?.brand,
      model: source?.model,
      scope: source?.scope,
    })
    if (source && 'attributes' in source) row.attributes = source.attributes
    row.identity = { ...row.identity!, ...source, definition: row.identity!.definition }
    row.today.since = at
    return row
  }

  function apply(state: Account, op: WorkshopOperation, refs: Map<string, WorkshopTarget>) {
    const data = (op.data ?? {}) as Record<string, any>
    const id = (value?: string) => (value ? (refs.get(value)?.id ?? value) : undefined)
    switch (op.kind) {
      case 'takeover':
        state.activated = true
        state.zone = data.zone ?? state.zone
        state.takenOverAt = op.at
        break
      case 'create': {
        const origin = data.sourceGearId && find(state, { kind: 'gear', id: data.sourceGearId })
        const identity =
          data.identity ?? (origin ? { name: origin.name, typeKey: origin.typeKey } : { name: '', typeKey: '' })
        state.rows.push(
          makeRow(op.target, identity, op.at, state.rows.filter(r => r.target.kind === 'part').length + 1),
        )
        break
      }
      case 'edit': {
        const row = find(state, op.target)
        if (!row || !data.identity) break
        const { name, typeKey, brand, model, attributes } = data.identity
        const identity = {
          ...data.identity,
          definition: row.identity?.definition ?? { target: op.target, typeKey: row.typeKey },
        }
        const versions = [
          ...(state.versions.get(op.target.id) ?? [{ at: Number.NEGATIVE_INFINITY, details: detailsOf(row) }]),
          { at: Date.parse(op.at), details: { name, typeKey, brand, model, attributes, identity } },
        ].sort((x, y) => x.at - y.at)
        state.versions.set(op.target.id, versions)
        Object.assign(row, versions.at(-1)!.details)
        break
      }
      case 'move':
        for (const move of data.moves ?? []) {
          const row = find(state, { kind: 'part', id: id(move.partId) })
          if (!row) continue
          const parent = move.parentId ? state.rows.find(r => r.target.id === id(move.parentId)) : undefined
          const gearId = id(move.gearId) ?? parent?.today.gearId
          row.today =
            gearId || parent
              ? {
                  state: 'mounted',
                  free: false,
                  active: true,
                  reminders: true,
                  gearId,
                  parentId: id(move.parentId),
                  slot: move.slot,
                  since: op.at,
                }
              : { ...storedLocation, since: op.at }
          row.at = row.today
        }
        place(state)
        break
      case 'status': {
        const row = find(state, op.target)
        if (!row || !data.state) break
        row.today = { ...row.today, state: data.state, active: data.state !== 'retired' && !row.today.free }
        row.at = row.today
        break
      }
      case 'opening': {
        const row = find(state, op.target)
        for (const [metric, value] of Object.entries(data.balances ?? {}))
          if (row) row.lifetime = { ...row.lifetime, [metric as WorkshopMetric]: fakeCounter(Number(value)) }
        break
      }
      case 'conversion': {
        const action = data.conversion?.action
        if (action === 'link' || action === 'convert') state.rows = state.rows.filter(r => r !== find(state, op.target))
        break
      }
      case 'catalog':
        state.catalog = data.catalog
        break
    }
  }

  function view(state: Account, query: WorkshopQuery & { cursor?: string }): WorkshopView {
    const search = query.search?.toLowerCase()
    const at = query.asOf ? Date.parse(query.asOf) : undefined
    const rows =
      at === undefined
        ? state.rows
        : state.rows.map(row => ({
            ...row,
            ...state.versions
              .get(row.target.id)
              ?.filter(version => version.at <= at)
              .at(-1)?.details,
          }))
    let items = rows.filter(row => !search || row.name.toLowerCase().includes(search))
    if (query.gear) items = items.filter(row => row.target.kind === 'part' && row.today.gearId === query.gear)
    const section = query.section ?? 'items'
    const { events, points, evidence, notices, anchorIssues, costs } = state.records
    const about = ({ target }: { target: WorkshopTarget }) =>
      (!query.gear && !query.part) ||
      target.id === (query.part ?? query.gear) ||
      (!!query.gear && find(state, target)?.today.gearId === query.gear)
    const within = ({ at }: { at: string }) =>
      (!query.from || at.slice(0, 10) >= query.from) && (!query.through || at.slice(0, 10) <= query.through)
    const operations = state.operations.filter(about)
    const lists: Partial<Record<string, unknown[]>> = {
      operations,
      events: events?.filter(event => about(event) && within(event)) ?? [],
      points: points?.filter(point => about(point) && within(point)) ?? [],
      evidence: evidence?.filter(about) ?? [],
      notices: notices?.filter(about) ?? [],
    }
    const list = lists[section] ?? items
    const offset = Number(query.cursor ?? 0)
    const limit = query.limit ?? 100
    const next = offset + limit < list.length ? String(offset + limit) : undefined
    const page = list.slice(offset, offset + limit)
    return structuredClone({
      revision: String(state.revision),
      zone: state.zone,
      activated: state.activated,
      takenOverAt: state.takenOverAt,
      now,
      asOf: query.asOf ?? now,
      range: {},
      view: query.view ?? 'inventory',
      section,
      mount: query.mount ?? 'all',
      gear: query.gear ? find(state, { kind: 'gear', id: query.gear }) : undefined,
      part: query.part ? find(state, { kind: 'part', id: query.part }) : undefined,
      items: section === 'items' ? (page as WorkshopRow[]) : [],
      positions: [],
      intervals: [],
      operations: section === 'operations' ? (page as WorkshopOperation[]) : [],
      evidence: section === 'evidence' ? (page as WorkshopEvidence[]) : [],
      events: section === 'events' ? (page as ServiceEvent[]) : undefined,
      points: section === 'points' ? (page as ServicePoint[]) : undefined,
      notices:
        section === 'notices'
          ? { counts: countNotices(list as Notice[]), matches: list.length, rows: page as Notice[] }
          : undefined,
      anchorIssues: anchorIssues?.filter(issue => about({ target: issue.target! })),
      costs: query.view === 'costs' ? costs : undefined,
      proposals: [],
      conflicts: [],
      legacyConflicts: [],
      counts: {
        audit: 0,
        events: 0,
        points: 0,
        notices: 0,
        items: items.length,
        intervals: 0,
        operations: operations.length,
        evidence: 0,
        proposals: 0,
        conflicts: 0,
        legacyConflicts: 0,
      },
      nextCursor: next,
    })
  }

  function preview(state: Account, request: WorkshopRequest): WorkshopPreview {
    guard(state, request)
    const refs = refsFor(request)
    return {
      revision: String(state.revision),
      digest: digestOf(state, request),
      operations: normalize(state, request, refs),
      references: Object.fromEntries(refs),
      impact: [],
      issues: findIssues(request),
    }
  }

  function commit(state: Account, request: WorkshopCommitRequest): WorkshopResult {
    if (!request.digest) throw invalid('request')
    const hashed = bodyHash(request)
    const receipt = state.receipts.get(request.requestId)
    if (receipt) {
      if (receipt.hash !== hashed || receipt.digest !== request.digest) throw conflict()
      return structuredClone(receipt.result)
    }
    guard(state, request)
    if (request.digest !== digestOf(state, request)) throw conflict()
    if (findIssues(request).some(issue => issue.severity === 'blocking')) throw invalid('unsettled')
    const refs = refsFor(request)
    const operations = normalize(state, request, refs)
    for (const op of operations) apply(state, op, refs)
    state.operations.push(...operations)
    state.revision += 1
    const result: WorkshopResult = {
      requestId: request.requestId,
      revision: String(state.revision),
      operationIds: operations.map(op => op.id),
      references: Object.fromEntries(refs),
    }
    state.receipts.set(request.requestId, { hash: hashed, digest: request.digest, result })
    return structuredClone(result)
  }

  async function handle<T>(path: string, options: CallOptions = {}): Promise<T> {
    const method = options.method ?? 'GET'
    calls.push({ account: account(), method, path, body: options.body && structuredClone(options.body) })
    options.signal?.throwIfAborted()
    const state = current()
    const [route, search = ''] = path.split('?')
    if (method === 'GET' && route === root) {
      const query: Record<string, unknown> = Object.fromEntries(new URLSearchParams(search))
      if (query.limit) query.limit = Number(query.limit)
      return view(state, query as WorkshopQuery) as T
    }
    if (method === 'POST' && route === `${root}/preview`) return preview(state, options.body as WorkshopRequest) as T
    if (method === 'POST' && route === `${root}/commit`) {
      const result = commit(state, options.body as WorkshopCommitRequest)
      if (lostResponses > 0) {
        lostResponses -= 1
        throw new TypeError('connection closed')
      }
      return result as T
    }
    throw new ApiError(404, `unhandled ${method} ${path}`)
  }

  return {
    handle,
    calls,
    /** Replaces the personal catalog the schema endpoint of the test should return. */
    catalog: (name = account()) => accounts.get(name)?.catalog,
    revision: (name = account()) => String(accounts.get(name)!.revision),
    rows: (name = account()) => structuredClone(accounts.get(name)!.rows),
    operations: (name = account()) => structuredClone(accounts.get(name)!.operations),
    commits: () => calls.filter(call => call.path === `${root}/commit`),
    /** Another client changes the account: the revision advances and a row may appear. */
    foreignWrite(row?: WorkshopRow, name = account()) {
      const state = accounts.get(name)!
      if (row) state.rows.push(structuredClone(row))
      state.revision += 1
    },
    /** Another client turns an entry into something else, so changes of it are refused from now on. */
    convert(id: string, name = account()) {
      const state = accounts.get(name)!
      for (const row of state.rows) if (row.target.id === id) row.review = 'converted'
      state.revision += 1
    },
    /** Reports these issues on every preview. A blocking issue also makes the commit answer 422. */
    reportIssues(resolve: (request: WorkshopRequest) => WorkshopIssue[]) {
      findIssues = resolve
    },
    /** The next commit is applied but its response never reaches the client. */
    loseNextCommitResponse() {
      lostResponses += 1
    },
  }
}

export type WorkshopFakeServer = ReturnType<typeof createWorkshopServer>
