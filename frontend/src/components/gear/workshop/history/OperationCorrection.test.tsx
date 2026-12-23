import { fireEvent, render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import type { ServiceEvent, WorkshopOperation, WorkshopQuery } from '@/api/workshop'
import { records, workshopRow } from '@/test/workshopDetailFixtures'
import { WorkshopMaintenance } from '../maintenance/Maintenance'
import type { StartReview } from '../WorkshopConfirmation'
import { useWorkshopLinks } from '../workshopLinks'
import { OperationCorrection } from './OperationCorrection'

const { useRecordsMock } = vi.hoisted(() => ({ useRecordsMock: vi.fn() }))
vi.mock('../useRecords', () => ({ useRecords: useRecordsMock }))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))
vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})

const target = { kind: 'part' as const, id: 'sealant' }
const at = '2025-03-01T10:00:00Z'
const refill: WorkshopOperation = {
  id: 'refill',
  requestId: 'request',
  kind: 'work',
  at,
  order: 1,
  sequence: 4,
  source: 'manual',
  version: 1,
  target,
  data: { actions: [{ kind: 'refill', partId: target.id, parentId: 'wheel' }] },
}
/** The server derives this entry from the work; it has no operation of its own. */
const event = { id: 'refill:sealant', operationId: 'refill', target, at, order: 1 } as ServiceEvent

const start = vi.fn<StartReview>()

function Log() {
  const rows = [workshopRow('part', target.id, 'Dichtmilch')]
  const links = useWorkshopLinks()
  return (
    <WorkshopMaintenance
      rows={rows}
      zone="UTC"
      now="2025-03-02T10:00:00Z"
      tab="log"
      events={[event]}
      onReview={vi.fn()}
      renderWorkCorrection={context => (
        <OperationCorrection {...context} rows={rows} zone="UTC" links={links} start={start} />
      )}
    />
  )
}

beforeEach(() => {
  start.mockClear()
  useRecordsMock.mockImplementation((query: WorkshopQuery, enabled = true) =>
    records(
      !enabled
        ? {}
        : query.section === 'operations'
          ? { operations: [refill], revision: 'read' }
          : query.section === 'events'
            ? { events: [event] }
            : { evidence: [] },
    ),
  )
  render(<Log />, { wrapper: MemoryRouter })
})

const dialog = () => within(screen.getByRole('dialog'))
const review = () => fireEvent.click(dialog().getByRole('button', { name: 'Änderungen prüfen' }))

it('corrects the work behind a refill from the maintenance log', () => {
  fireEvent.click(screen.getByRole('button', { name: 'Bearbeiten' }))
  expect(useRecordsMock).toHaveBeenCalledWith(
    { view: 'history', part: target.id, mount: 'period', section: 'operations' },
    true,
    true,
  )
  fireEvent.change(dialog().getByLabelText('Notiz'), { target: { value: 'Neue Flasche' } })
  review()
  expect(start).toHaveBeenCalledWith(
    [
      expect.objectContaining({
        supersedes: 'refill',
        data: expect.objectContaining({ actions: [expect.objectContaining({ note: 'Neue Flasche' })] }),
      }),
    ],
    expect.any(Function),
    'read',
  )
})

it('cancels the work behind a refill from the maintenance log', () => {
  fireEvent.click(screen.getByRole('button', { name: 'Löschen' }))
  review()
  expect(start.mock.lastCall?.[0]).toEqual([expect.objectContaining({ kind: 'cancel', supersedes: 'refill' })])
})
