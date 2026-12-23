import { render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { WorkshopOperation, ServiceImpact, TaskStatus } from '@/api/workshop'
import { MaintenanceImpact } from './MaintenanceImpact'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

const target = { kind: 'part', id: 'chain' }
const task: TaskStatus = {
  id: 'op-new-task',
  target,
  oneOff: false,
  since: '2026-03-01T00:00:00Z',
  state: 'current',
  primary: 0,
}
const empty = { tasks: [], measurements: [], forecasts: [] }

it('names a task the request creates instead of a generic placeholder', () => {
  const impact = [{ target, before: empty, after: { ...empty, tasks: [task] } }] as unknown as ServiceImpact[]
  const operations = [
    {
      id: 'op-new-task',
      kind: 'service',
      target,
      data: { service: { task: { name: 'Wax the chain' } } },
    },
  ] as unknown as WorkshopOperation[]
  render(<MaintenanceImpact impact={impact} rows={[{ target, name: 'Chain' }]} operations={operations} />)
  expect(screen.getByText('Wax the chain')).toBeTruthy()
  expect(screen.queryByText(/^(Maintenance task|Wartungsaufgabe)$/)).toBeNull()
})

it('explains a new measurement series without a reading instead of leaving it empty', () => {
  const series = { id: 'op-new-series', unit: 'mm', warning: false }
  const impact = [{ target, before: empty, after: { ...empty, measurements: [series] } }] as unknown as ServiceImpact[]
  render(<MaintenanceImpact impact={impact} rows={[{ target, name: 'Chain' }]} />)
  expect(screen.getByText(/^(No readings recorded yet\.|Noch keine Messwerte erfasst\.)$/)).toBeTruthy()
})

it('states where calendar days begin to count and when they run out', () => {
  const calendar = {
    ...task,
    dueAt: '2026-05-10T00:00:00Z',
    conditions: [
      {
        metric: 'elapsed_days',
        limit: 90,
        since: '2026-02-09T10:00:00Z',
        state: 'current',
        value: 30,
        minimum: 30,
        remaining: 60,
        complete: true,
        certainty: 'exact',
      },
    ],
  }
  const impact = [{ target, before: empty, after: { ...empty, tasks: [calendar] } }] as unknown as ServiceImpact[]
  render(<MaintenanceImpact impact={impact} rows={[{ target, name: 'Chain' }]} />)
  expect(screen.getByText(/^(Calendar days count from|Kalendertage zählen ab) .*2026$/)).toBeTruthy()
  expect(screen.getByText(/^(Calendar deadline|Kalenderfrist) .*10.*2026$/)).toBeTruthy()
})
