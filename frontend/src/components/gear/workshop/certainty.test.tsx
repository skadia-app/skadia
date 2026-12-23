import { render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { MetricCertainty, ConditionStatus } from '@/api/workshop'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatWorkshopReading, sumReadings } from './format'
import { Condition } from './maintenance/CareLists'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

const reading = (value: number, minimum: number, certainty: MetricCertainty['certainty']) => ({
  value,
  minimum,
  certainty,
})

function Sum({ readings }: { readings: Parameters<typeof sumReadings>[0] }) {
  return <output>{formatWorkshopReading('activity_count', sumReadings(readings), useUnitFormatters())}</output>
}

it.each([
  ['only exact values', [reading(3, 3, 'exact'), reading(4, 4, 'exact')], '7'],
  ['a gap', [reading(3, 3, 'exact'), reading(4, 4, 'minimum')], '≥ 7'],
  // A contradicting balance can prove more than the shown value.
  ['a contradiction', [reading(3, 5, 'minimum')], '≥ 5'],
  ['only estimates', [reading(9, 2, 'estimate'), reading(4, 4, 'exact')], '≈ 13'],
  ['an estimate beside a gap', [reading(9, 2, 'estimate'), reading(3, 4, 'minimum')], '≥ ≈ 13'],
  ['no reading', [], '—'],
])('marks a sum with %s once', (_, readings, text) => {
  render(<Sum readings={readings} />)
  expect(screen.getByRole('status').textContent).toBe(text)
})

it('keeps the estimate of a task beside its proven minimum', () => {
  const value: ConditionStatus = {
    metric: 'activity_count',
    limit: 20,
    state: 'unclear',
    value: 12,
    minimum: 5,
    remaining: 15,
    complete: false,
    certainty: 'estimate',
    historyGap: false,
    missingReadings: 0,
    source: 'confirmation',
  }
  render(<Condition value={value} />)
  expect(screen.getByRole('listitem')).toHaveTextContent('Etwa 12 von 20')
  expect(screen.getByText('Belegt sind mindestens 5')).toBeInTheDocument()
})
