import { render, screen, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { WorkshopEvidence } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { ActivityUsage } from './ActivityUsage'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

function row(id: string, readings: WorkshopEvidence['readings'], extra: Partial<WorkshopEvidence> = {}) {
  const evidence: WorkshopEvidence = {
    target: { kind: 'part', id: 'insole' },
    gearId: 'shoes',
    activityId: id,
    sessionId: id,
    startedAt: '2026-04-01T08:00:00Z',
    suppressed: false,
    provisional: false,
    readings,
    ...extra,
  }
  return { key: id, evidence, title: id, subtitle: null }
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

it('names a source only where the value is not the recorded one and leaves out metrics without readings', () => {
  render(
    <ActivityUsage
      rows={[
        row('Morning run', { distance_m: { value: 10000, source: 'recorded' } }),
        row('Corrected run', { distance_m: { value: 8000, source: 'override' } }, { coveredByOpening: ['distance_m'] }),
        row('Unclear run', { distance_m: { value: 5000, source: 'conflicting_overrides' } }),
      ]}
    />,
  )
  const [recorded, corrected, unclear] = screen.getAllByRole('listitem')
  expect(recorded).toHaveTextContent('10.0 km')
  expect(recorded).not.toHaveTextContent('Recorded')
  expect(corrected).toHaveTextContent('Manually corrected')
  expect(within(corrected).getByText(/ · /)).toBeTruthy()
  // A value under dispute is not shown as if it counted.
  expect(unclear).toHaveTextContent('Conflicting corrections')
  expect(unclear).not.toHaveTextContent('5.0 km')
  expect(within(recorded).getAllByRole('term')).toHaveLength(1)
})
