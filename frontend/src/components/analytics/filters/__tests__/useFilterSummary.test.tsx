import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook } from '@testing-library/react'
import i18n from 'i18next'
import type { ReactNode } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { activeFilterCount, useAnalyticsFilters, type AnalyticsFilterState } from '@/lib/analyticsFilters'
import { useFilterSummary } from '../useFilterSummary'

vi.mock('@/api/tags', () => ({ fetchTags: vi.fn(async () => []) }))
vi.mock('@/api/gear', () => ({ fetchGear: vi.fn(async () => []) }))

const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })

function wrapper({ children }: { children: ReactNode }) {
  return (
    <QueryClientProvider client={client}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  )
}

/** A value that turns the filter on, whatever its type. */
function turnedOn(neutral: unknown): unknown {
  if (Array.isArray(neutral)) return ['1']
  return neutral === null ? false : '1'
}

describe('useFilterSummary', () => {
  beforeEach(() => i18n.changeLanguage('en'))

  it('names every filter that the page counts', () => {
    const neutral = renderHook(() => useAnalyticsFilters(), { wrapper }).result.current.filters
    const counted = (Object.keys(neutral) as Array<keyof AnalyticsFilterState>)
      .map(key => [key, { ...neutral, [key]: turnedOn(neutral[key]) } as AnalyticsFilterState] as const)
      .filter(([, filters]) => activeFilterCount(filters) > 0)

    expect(counted.length).toBeGreaterThan(20)
    for (const [key, filters] of counted) {
      const { result } = renderHook(() => useFilterSummary(filters), { wrapper })
      expect(result.current, key).toHaveLength(1)
    }
  })

  // No control sets them; links from earlier versions do, and the statistics apply them.
  it('names the time of day and the intensity of an old link', () => {
    const neutral = renderHook(() => useAnalyticsFilters(), { wrapper }).result.current.filters
    const filters = { ...neutral, timeOfDay: ['abend', 'nacht'], intensity: ['locker', 'other'] }

    expect(activeFilterCount(filters)).toBe(2)
    const { result } = renderHook(() => useFilterSummary(filters), { wrapper })
    expect(result.current).toEqual(['Time of day: Evening, Night', 'Intensity: Easy, other'])
  })
})
