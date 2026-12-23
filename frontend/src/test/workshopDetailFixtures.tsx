import { vi } from 'vitest'
import type { Gear } from '@/api/types'
import type { WorkshopOperation, WorkshopRow, WorkshopView } from '@/api/workshop'
import type { EquipmentDetailProps } from '@/components/gear/workshop/detail/types'

// Synthetic fixtures shared by the equipment tab tests.
const where = { state: 'active', free: false, active: true, reminders: true } as const

export function workshopRow(kind: string, id: string, name: string, extra: Partial<WorkshopRow> = {}): WorkshopRow {
  return {
    target: { kind, id },
    name,
    typeKey: kind === 'gear' ? 'bike' : 'bike.chain',
    review: 'none',
    today: where,
    at: where,
    totals: {},
    lifetime: {},
    ...extra,
  }
}

const detailGear: Gear = {
  id: 'bike',
  user_id: 'owner',
  name: 'Trail bike',
  type: 'bike',
  scope: 'bike',
  brand: 'Example',
  model: 'Ridge',
  purchased_at: '2024-04-02T00:00:00Z',
  status: 'active',
  is_retired: false,
  total_distance_m: 1000,
  total_elevation_gain_m: 100,
  total_elevation_loss_m: 90,
  total_time_s: 3600,
  total_moving_time_s: 3600,
  total_activities: 4,
  created_at: '2024-04-02T00:00:00Z',
  applicable_sport_predicates: [],
}

export const detailHead = {
  revision: 'r1',
  zone: 'UTC',
  now: '2026-03-02T10:00:00Z',
  asOf: '2026-03-02T10:00:00Z',
  activated: true,
  range: {},
  gear: workshopRow('gear', 'bike', 'Trail bike'),
  items: [],
  rotations: [],
  counts: { items: 2 },
} as unknown as WorkshopView

export function operation(id: string, kind: string, at: string): WorkshopOperation {
  return {
    id,
    kind,
    at,
    requestId: id,
    sequence: 1,
    order: 1,
    version: 1,
    source: 'manual',
    target: { kind: 'gear', id: 'bike' },
    data: null,
  }
}

export function records(view?: Partial<WorkshopView>, extra: Record<string, unknown> = {}) {
  return { view, more: false, pending: !view, failed: false, load: vi.fn(), retry: vi.fn(), ...extra }
}

export function detailProps(overrides: Partial<EquipmentDetailProps> = {}) {
  const links = {
    search: new URLSearchParams(),
    partId: undefined as string | undefined,
    edit: vi.fn(),
    switchTab: vi.fn(),
    openNotice: vi.fn(),
    openAll: vi.fn(),
    openTarget: vi.fn(),
    navigate: vi.fn(),
    url: vi.fn(() => '/gear'),
    tab: 'overview',
    reviewLinks: {
      onHistory: vi.fn(),
      onPart: vi.fn(),
      onGear: vi.fn(),
      onRules: vi.fn(),
      onActivity: vi.fn(),
      onDocuments: vi.fn(),
    },
  }
  const editors = {
    open: vi.fn(),
    openEquipment: vi.fn(),
    openNewPart: vi.fn(),
    openTemplate: vi.fn(),
    openMounting: vi.fn(),
    openStart: vi.fn(),
    onRetroactive: vi.fn(),
    start: vi.fn(),
    inventory: [] as WorkshopRow[],
    element: <></>,
  }
  const selection = {
    selection: { preset: 'all' },
    today: '2026-03-02',
    range: {},
    rangeValid: true,
    asOfValid: true,
    historical: false,
    setRange: vi.fn(),
    setAsOf: vi.fn(),
  }
  return {
    gear: detailGear,
    head: detailHead,
    rows: [workshopRow('part', 'chain', 'Chain #3')],
    selection,
    links,
    editors,
    ...overrides,
  } as unknown as Omit<EquipmentDetailProps, 'links' | 'editors'> & {
    links: typeof links & EquipmentDetailProps['links']
    editors: typeof editors & EquipmentDetailProps['editors']
  }
}
