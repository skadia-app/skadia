import { beforeEach, describe, expect, it, vi } from 'vitest'
import { cancelCare, eventLegacy } from './commands'
import type { MaintenanceProps } from './types'
import type { ServiceEvent, WorkshopView } from '@/api/workshop'

const { owner, recorded } = vi.hoisted(() => ({
  owner: vi.fn(() => 'owner'),
  /** What the editors read for the equipment or part they work on. */
  recorded: { view: {} as Partial<WorkshopView>, state: {} },
}))

vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})
vi.mock('../useRecords', async () => {
  const { records } = await import('@/test/workshopDetailFixtures')
  return { useRecords: () => records(recorded.view, recorded.state) }
})
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useCurrentUserId: owner,
}))

const target = { kind: 'part', id: 'chain' }
const start = '2025-01-21T07:15:29.123456Z'
const onReview = vi.fn<MaintenanceProps['onReview']>()
beforeEach(() => {
  onReview.mockClear()
  recorded.view = { operations: [], evidence: [], events: [], points: [] }
  recorded.state = {}
  owner.mockReturnValue('owner')
})

describe('Workshop maintenance review batches', () => {
  it('preserves imported source identity on deletion after a correction', () => {
    const event: ServiceEvent = {
      id: 'imported-event',
      legacy: true,
      operationId: 'correction',
      order: 4,
      target,
      at: start,
    }
    expect(cancelCare(target, start, event.operationId, eventLegacy(event))).toMatchObject({
      kind: 'service',
      supersedes: 'correction',
      data: { service: { legacy: { kind: 'gear_service_events', id: 'imported-event' } } },
    })
  })
})
