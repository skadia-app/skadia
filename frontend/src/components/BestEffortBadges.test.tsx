import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { i18n } from '@/i18n/i18n'
import { ToastProvider } from '@/lib/toast'
import { BestEffortBadges } from './BestEffortBadges'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'imperial' }),
}))

describe('BestEffortBadges unit formatting', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  it('formats near-miss power differences with locale-aware fixed units', () => {
    render(
      <BestEffortBadges
        activityId="activity-1"
        bestEfforts={[]}
        nearMisses={[
          {
            category: 'power_20min',
            sport_group: 'cycling',
            diff_watts: 12345.6,
          },
        ]}
      />,
    )

    expect(screen.getByText('12,346 W off 20 min PR')).toBeInTheDocument()
    expect(screen.queryByText('12346 W off 20 min PR')).not.toBeInTheDocument()
  })

  it.each([
    ['sup_longest_distance', 800, '2,625 ft off'],
    ['sup_longest_duration', 95, '1m 35s off'],
    ['sup_most_elevation', 10, '33 ft off'],
    ['sup_biggest_climb', 5, '16 ft off'],
  ])('shows the difference of %s in its own unit', (category, diff_watts, expected) => {
    render(
      <BestEffortBadges
        activityId="activity-1"
        bestEfforts={[]}
        nearMisses={[{ category, sport_group: 'cycling', diff_watts }]}
      />,
    )

    expect(screen.getByText(new RegExp(`^${expected} `))).toBeInTheDocument()
  })

  it('marks a best effort that is probably a measurement error', () => {
    const effort = {
      activity_id: 'activity-1',
      sport_group: 'cycling',
      achieved_at: '2025-06-01T08:00:00Z',
      rank: 1,
      elapsed_time_s: 600,
    }
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ToastProvider>
          <BestEffortBadges
            activityId="activity-1"
            bestEfforts={[
              { ...effort, id: 'effort-1', category: 'dist_5km' },
              { ...effort, id: 'effort-2', category: 'dist_10km', suspicious: true },
            ]}
            nearMisses={[]}
          />
        </ToastProvider>
      </QueryClientProvider>,
    )

    expect(screen.getAllByText('Suspicious')).toHaveLength(1)
  })
})
