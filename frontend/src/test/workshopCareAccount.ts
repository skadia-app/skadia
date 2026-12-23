import type { ServiceEvent, ServiceTask, WorkshopCounter, WorkshopOperation } from '@/api/workshop'
import { type FakeAccountSeed, fakeRow } from './workshopFakeServer'

// A synthetic account whose chain has a maintenance history, for tests that run the maintenance plan and the history
// against the workshop test server.

export const bikeTarget = { kind: 'gear', id: 'bike' }
export const chainTarget = { kind: 'part', id: 'chain' }

export function careOperation(id: string, extra: Partial<WorkshopOperation> = {}): WorkshopOperation {
  return {
    id,
    requestId: `request-${id}`,
    kind: 'service',
    at: '2025-05-10T08:00:00Z',
    order: 1,
    sequence: 1,
    version: 1,
    source: 'manual',
    target: chainTarget,
    data: {},
    ...extra,
  }
}

/** The start of the waxing task, before the opening balance of the chain. */
export const taskStart = '2025-01-10T08:00:00Z'
const openingAt = '2025-02-01T00:00:00Z'

export const waxing: ServiceTask = {
  id: 'waxing',
  operationId: 'waxing-op',
  name: 'Kette wachsen',
  target: chainTarget,
  zone: 'Europe/Berlin',
  start: taskStart,
  conditions: [{ metric: 'distance_m', limit: 500_000 }],
}

const opened = { value: 0, minimum: 0, missing: 0, conflicts: 0, provisional: false }
const distance: WorkshopCounter = {
  value: 560_000,
  minimum: 560_000,
  opening: { at: openingAt, value: 500_000, source: 'manual', target: chainTarget, estimated: false },
  unattributed: 0,
  source: 'opening',
  complete: true,
  certainty: 'exact',
  historyGap: false,
  missingReadings: 0,
  estimated: false,
  conflict: false,
  provisional: false,
  before: opened,
  after: opened,
}

export const ride = {
  activityId: 'ride-1',
  activityTitle: 'Feierabendrunde',
  startedAt: '2025-05-10T06:00:00Z',
  endedAt: '2025-05-10T08:00:00Z',
}

/** The chain was waxed after a ride; the log lists the entry with the task it completed. */
export const waxed: ServiceEvent = {
  id: 'waxed',
  operationId: 'waxed-op',
  target: chainTarget,
  at: ride.endedAt,
  order: 1,
  taskIds: [waxing.id],
  notes: 'Heißwachs',
}

export function careAccount(): FakeAccountSeed {
  const mounted = {
    state: 'mounted',
    free: false,
    active: true,
    reminders: true,
    gearId: bikeTarget.id,
    position: 'chain',
  } as const
  return {
    rows: [
      fakeRow('gear', 'bike', 'Tourenrad', 'bike'),
      fakeRow('part', 'chain', 'Kette', 'bike.chain', {
        today: mounted,
        at: mounted,
        lifetime: { distance_m: distance },
        care: { definitions: [waxing], tasks: null, forecasts: null, series: null, measurements: null },
      }),
    ],
    records: {
      operations: [
        careOperation('waxing-op', {
          at: taskStart,
          data: { service: { task: { name: waxing.name, start: taskStart, conditions: waxing.conditions } } },
        }),
        careOperation('share-op', {
          kind: 'share',
          at: openingAt,
          sequence: 2,
          data: { since: taskStart, balances: { distance_m: 35_000 } },
        }),
        careOperation('waxed-op', {
          at: waxed.at,
          sequence: 3,
          data: {
            service: { event: { taskIds: [waxing.id], notes: waxed.notes } },
            anchor: { activityId: ride.activityId, boundary: 'end' },
          },
        }),
      ],
      events: [waxed],
      evidence: [
        {
          ...ride,
          target: chainTarget,
          gearId: bikeTarget.id,
          sessionId: 's1',
          suppressed: false,
          provisional: false,
          readings: {},
        },
      ],
      costs: {
        totals: [],
        postings: [],
        relatedPurchases: [],
        issues: [],
        receipts: [],
        operations: {},
        receiptOperations: {},
      },
    },
  }
}
