import { render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { WorkshopOperation } from '@/api/workshop'
import '@/i18n/i18n'
import { OpeningShareFields, openingShares, validShares } from './OpeningShareFields'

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
