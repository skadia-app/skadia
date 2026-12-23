import { vi } from 'vitest'
import type { WorkshopRow, WorkshopView } from '@/api/workshop'

// Synthetic fixtures shared by the workshop tests.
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

export function records(view?: Partial<WorkshopView>, extra: Record<string, unknown> = {}) {
  return { view, more: false, pending: !view, failed: false, load: vi.fn(), retry: vi.fn(), ...extra }
}
