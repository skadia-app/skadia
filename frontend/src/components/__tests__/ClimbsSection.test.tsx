import { describe, it, expect, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { fetchActivityClimbs } from '@/api/enrichment'
import type { Climb } from '@/api/types'

const mockUserPrefs = vi.hoisted((): { locale: 'de' | 'en'; units: 'metric' | 'imperial' } => ({
  locale: 'de',
  units: 'metric',
}))

vi.mock('@/api/enrichment', () => ({
  fetchActivityClimbs: vi.fn(),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
}))

import '@/i18n/i18n'
import ClimbsSection from '../ClimbsSection'

const climb = (id: string): Climb => ({
  id,
  climb_number: 1,
  start_distance_m: 1000,
  end_distance_m: 1600,
  length_m: 600,
  elevation_gain_m: 42,
  avg_gradient_pct: 7,
  max_gradient_pct: 11,
  category: '4',
  sport_class: null,
})

const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
const onHover = vi.fn()
const section = (lifts: object = {}) => (
  <QueryClientProvider client={client}>
    <ClimbsSection activity={{ id: 'act-1', ...lifts }} onClimbHover={onHover} />
  </QueryClientProvider>
)

describe('ClimbsSection', () => {
  beforeEach(() => {
    client.clear()
    vi.mocked(fetchActivityClimbs)
      .mockReset()
      .mockResolvedValue([climb('climb-1')])
    mockUserPrefs.locale = 'de'
    mockUserPrefs.units = 'metric'
  })

  it('explains that max gradient uses a 50m window', async () => {
    render(section())

    expect(await screen.findByText('Max. Steigung')).toBeInTheDocument()
    expect(screen.getByTitle(/50-m-Abschnitt/)).toBeInTheDocument()
  })

  it('formats climb length and elevation with user units', async () => {
    mockUserPrefs.units = 'imperial'

    render(section())

    expect(await screen.findByText('1.969 ft')).toBeInTheDocument()
    expect(screen.getByText('138 ft')).toBeInTheDocument()
    expect(screen.queryByText('600 m')).not.toBeInTheDocument()
    expect(screen.queryByText('42 m')).not.toBeInTheDocument()
  })

  it('reads the climbs again when the lifts of the activity change', async () => {
    const fetch = vi.mocked(fetchActivityClimbs)
    fetch.mockResolvedValueOnce([climb('own'), climb('lift')]).mockResolvedValueOnce([climb('own')])
    const { rerender } = render(section())
    expect(await screen.findByText('(2)')).toBeInTheDocument()

    const lifts = { lift_count: 1, lift_duration_s: 600, lift_distance_m: 1500 }
    rerender(section(lifts))
    // The list stays in place while the new one loads.
    expect(screen.getByText('(2)')).toBeInTheDocument()
    expect(await screen.findByText('(1)')).toBeInTheDocument()

    rerender(section({ ...lifts }))
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it('releases the marked climb when the list changes', async () => {
    vi.mocked(fetchActivityClimbs)
      .mockResolvedValueOnce([climb('own')])
      .mockResolvedValueOnce([])
    const { rerender } = render(section())
    fireEvent.click(await screen.findByText('600 m'))
    expect(onHover).toHaveBeenLastCalledWith({ startKm: 1, endKm: 1.6 })

    rerender(section({ lift_count: 1 }))
    await waitFor(() => expect(screen.queryByText('600 m')).not.toBeInTheDocument())
    expect(onHover).toHaveBeenLastCalledWith(null)
  })
})
