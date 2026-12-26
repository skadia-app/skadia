import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { ComparedPerformance } from '@/hooks/useSegmentPerformances'
import { SegmentActivityList } from './SegmentActivityList'

const performance = (id: string, activityId: string): ComparedPerformance => ({
  id,
  activity_id: activityId,
  elapsed_time_s: 600,
  moving_time_s: 600,
  started_at: '2026-05-20T12:00:00Z',
  sport_type: 'cycling',
  leaderboard_sport_type: 'cycling',
  comparable: true,
  title: `Fahrt ${id}`,
  is_reverse: false,
})

beforeEach(async () => {
  await i18n.changeLanguage('de')
})

it('counts an activity with several laps once', () => {
  render(
    <MemoryRouter>
      <SegmentActivityList
        performances={[performance('1', 'a'), performance('2', 'a'), performance('3', 'b')]}
        totalActivitiesInSelection={2}
        hasAnyPerformances={true}
        isLoading={false}
        isFetching={false}
        isError={false}
        onRetry={vi.fn()}
      />
    </MemoryRouter>,
  )
  expect(screen.getAllByRole('button', { name: /Fahrt/ })).toHaveLength(3)
  expect(screen.getByText('2 Aktivitäten')).toBeInTheDocument()
})

it('shows distinct states for no own rides, empty date range, and load failure with retry', () => {
  const onRetry = vi.fn()
  const { rerender } = render(
    <MemoryRouter>
      <SegmentActivityList
        performances={[]}
        totalActivitiesInSelection={0}
        hasAnyPerformances={false}
        isLoading={false}
        isFetching={false}
        isError={false}
        onRetry={onRetry}
      />
    </MemoryRouter>,
  )
  expect(screen.getByText('Noch keine eigenen Fahrten')).toBeInTheDocument()

  rerender(
    <MemoryRouter>
      <SegmentActivityList
        performances={[]}
        totalActivitiesInSelection={2}
        hasAnyPerformances={true}
        isLoading={false}
        isFetching={false}
        isError={false}
        onRetry={onRetry}
      />
    </MemoryRouter>,
  )
  expect(screen.getByText('Keine Fahrten im gewählten Zeitraum.')).toBeInTheDocument()

  rerender(
    <MemoryRouter>
      <SegmentActivityList
        performances={[]}
        totalActivitiesInSelection={0}
        hasAnyPerformances={false}
        isLoading={false}
        isFetching={false}
        isError={true}
        onRetry={onRetry}
      />
    </MemoryRouter>,
  )
  expect(screen.getByRole('alert')).toHaveTextContent('Eigene Fahrten konnten nicht geladen werden.')
  fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
  expect(onRetry).toHaveBeenCalledOnce()
})

it('keeps the rides visible when loading them again fails', () => {
  render(
    <MemoryRouter>
      <SegmentActivityList
        performances={[performance('1', 'a')]}
        totalActivitiesInSelection={1}
        hasAnyPerformances={true}
        isLoading={false}
        isFetching={true}
        isError={true}
        onRetry={vi.fn()}
      />
    </MemoryRouter>,
  )
  expect(screen.getByRole('alert')).toBeInTheDocument()
  expect(screen.getByRole('button', { name: /Fahrt 1/ })).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Erneut versuchen' })).toBeDisabled()
})
