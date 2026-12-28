import { render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { WorkshopCounter, WorkshopOperation } from '@/api/workshop'
import '@/i18n/i18n'
import { OpeningShareFields, openingShares, shareChanges, validShares } from './OpeningShareFields'

it('keeps a recorded share above the opening valid until it is changed', () => {
  const target = { kind: 'part', id: 'chain' } as const
  const at = '2025-04-01T00:00:00Z'
  const since = '2025-03-01T00:00:00Z'
  const row = { target, lifetime: { distance_m: { opening: { at, value: 1000 } } } } as unknown as Parameters<
    typeof openingShares
  >[0]['row']
  const operations = [
    { id: 'share', kind: 'share', target, at, data: { since, balances: { distance_m: 1100 } } },
  ] as unknown as WorkshopOperation[]
  const shares = (distance?: string) =>
    openingShares(
      { row, conditions: [{ metric: 'distance_m', limit: 5000 }], since, units: 'metric', operations },
      distance === undefined ? {} : { distance_m: distance },
    )
  expect(validShares(shares())).toBe(true)
  expect(validShares(shares('0.9'))).toBe(true)
  expect(validShares(shares('1.2'))).toBe(false)

  render(<OpeningShareFields shares={shares()} units="metric" open onChange={vi.fn()} />)
  expect(screen.getByRole<HTMLInputElement>('textbox').validity.valid).toBe(true)
})

it('updates the active share at the merged target and keeps its unchosen metric', () => {
  const target = { kind: 'part', id: 'chain' } as const
  const earlier = { kind: 'part', id: 'duplicate' } as const
  const at = '2025-04-01T00:00:00Z'
  const since = '2025-03-01T00:00:00Z'
  const evidence = { value: 0, minimum: 0, missing: 0, conflicts: 0, provisional: false }
  const counter = (value: number): WorkshopCounter => ({
    value,
    minimum: value,
    unattributed: 0,
    source: 'opening',
    complete: true,
    certainty: 'exact',
    historyGap: false,
    missingReadings: 0,
    estimated: false,
    provisional: false,
    conflict: false,
    before: evidence,
    after: evidence,
    opening: { target, at, value, source: 'manual', estimated: false },
  })
  const row = {
    target,
    lifetime: {
      distance_m: counter(1000),
      activity_count: counter(12),
    },
  }
  const operation = { kind: 'share', target: earlier, editTarget: target, at } as WorkshopOperation
  const operations: WorkshopOperation[] = [
    { ...operation, id: 'unchosen', activeShareMetrics: [], data: { since, balances: { distance_m: 300 } } },
    {
      ...operation,
      id: 'chosen',
      activeShareMetrics: ['distance_m'],
      data: { since, balances: { distance_m: 500, activity_count: 7 } },
      editData: { since, balances: { distance_m: 600, activity_count: 7 } },
    },
  ]
  const shares = openingShares(
    {
      row,
      conditions: [
        { metric: 'distance_m', limit: 5000 },
        { metric: 'activity_count', limit: 15 },
      ],
      since,
      units: 'metric',
      operations,
    },
    { distance_m: '0.8' },
  )
  expect(shares).toMatchObject([
    { metric: 'distance_m', recorded: 600 },
    { metric: 'activity_count', text: '' },
  ])
  expect(shareChanges(target, since, shares)).toEqual([
    {
      kind: 'share',
      supersedes: 'chosen',
      target,
      at,
      data: { since, balances: { distance_m: 800, activity_count: 7 } },
    },
  ])
})
