import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { MemoryRouter, Route, Routes } from 'react-router-dom'

import type { Workout } from '@/api/types'
import { fetchWorkout } from '@/api/workouts'
import { i18n } from '@/i18n/i18n'
import WorkoutDetailPage from './WorkoutDetailPage'

const userPrefs = vi.hoisted(() => ({ locale: 'en', units: 'imperial' as 'metric' | 'imperial' }))

vi.mock('@/api/workouts', () => ({
  fetchWorkout: vi.fn(),
}))

vi.mock('@/components/activity/WorkoutOverview', () => ({
  WorkoutOverview: () => null,
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => userPrefs,
}))

function renderWorkoutDetail() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={['/workouts/workout-1']}>
        <Routes>
          <Route path="/workouts/:id" element={<WorkoutDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

function workout(): Workout {
  return {
    id: 'workout-1',
    name: 'Tempo',
    num_valid_steps: 1,
    pool_length_m: 25,
    steps: [
      {
        message_index: 0,
        step_name: 'Interval',
        duration_type: 1,
        // FIT stores distances in centimetres.
        duration_value: 160934,
        intensity: 0,
      },
    ],
    activities: [
      {
        id: 'activity-1',
        title: 'Done run',
        started_at: '2026-05-01T08:00:00Z',
        sport_type: 'running',
        distance_m: 3218.688,
        elapsed_time_s: 1800,
      },
    ],
  }
}

/** Steps with the values of the FIT profile (intensity, duration type, scales). */
function intervalWorkout(): Workout {
  return {
    id: 'workout-1',
    name: 'Intervals',
    num_valid_steps: 7,
    steps: [
      { message_index: 0, duration_type: 0, duration_value: 600_000, intensity: 2 },
      { message_index: 1, duration_type: 1, duration_value: 100_000, intensity: 0 },
      { message_index: 2, duration_type: 1, duration_value: 5_000, intensity: 1 },
      // Repeat from step 1, five times in total.
      { message_index: 3, duration_type: 6, duration_value: 1, target_value: 5 },
      { message_index: 4, duration_type: 5, intensity: 4 },
      // Repeat until a time: the target is not a number of repetitions.
      { message_index: 5, duration_type: 7, duration_value: 4, target_value: 900_000 },
      { message_index: 6, duration_type: 28, duration_value: 90_000, intensity: 3 },
    ],
  }
}

function stepCells(): string[][] {
  return screen
    .getAllByRole('row')
    .slice(1)
    .map(row =>
      within(row)
        .getAllByRole('cell')
        .slice(2)
        .map(cell => cell.textContent ?? ''),
    )
}

describe('WorkoutDetailPage step meanings', () => {
  beforeEach(async () => {
    userPrefs.locale = 'en'
    userPrefs.units = 'metric'
    vi.clearAllMocks()
    await i18n.changeLanguage('en')
  })

  it('reads intensities, distances and repeats as the FIT profile defines them', async () => {
    vi.mocked(fetchWorkout).mockResolvedValue(intervalWorkout())

    renderWorkoutDetail()

    expect(await screen.findByText('Intervals')).toBeInTheDocument()
    expect(stepCells()).toEqual([
      ['10 min', 'Warm-up'],
      ['1.00 km', 'Active'],
      ['50 m', 'Rest'],
      ['repeat 5x', '—'],
      ['Open', 'Recovery'],
      ['Repeat', '—'],
      ['1m 30s', 'Cool-down'],
    ])
  })

  it('shows repetitions, open steps, exercises and nested repeats', async () => {
    vi.mocked(fetchWorkout).mockResolvedValue({
      id: 'workout-1',
      name: 'Strength',
      num_valid_steps: 6,
      steps: [
        { message_index: 0, duration_type: 5, intensity: 2 },
        { message_index: 1, duration_type: 29, duration_value: 12, exercise_category: 28, intensity: 0 },
        // An intensity the profile does not know, with a name of its own next to the exercise.
        {
          message_index: 2,
          duration_type: 29,
          duration_value: 1,
          exercise_category: 19,
          step_name: 'Hold',
          intensity: 9,
        },
        // -2 is how the FIT value for an unknown exercise is stored.
        { message_index: 3, duration_type: 1, duration_value: 125_000, exercise_category: -2 },
        { message_index: 4, duration_type: 6, duration_value: 1, target_value: 3 },
        { message_index: 5, duration_type: 6, duration_value: 0, target_value: 2 },
      ],
    })

    renderWorkoutDetail()

    expect(await screen.findByText('Strength')).toBeInTheDocument()
    const rows = screen
      .getAllByRole('row')
      .slice(1)
      .map(row =>
        within(row)
          .getAllByRole('cell')
          .slice(1)
          .map(cell => cell.textContent ?? ''),
      )
    expect(rows).toEqual([
      ['—', 'Open', 'Warm-up'],
      ['Squat', '12 reps', 'Active'],
      ['HoldPlank', '1 rep', '9'],
      ['—', '1.25 km', '—'],
      ['—', 'repeat 3x', '—'],
      ['—', 'repeat 2x', '—'],
    ])
  })
})

describe('WorkoutDetailPage unit preferences', () => {
  beforeEach(async () => {
    userPrefs.locale = 'en'
    userPrefs.units = 'imperial'
    vi.clearAllMocks()
    await i18n.changeLanguage('en')
  })

  it('rounds short imperial steps without adding distance and keeps the one-mile step', async () => {
    vi.mocked(fetchWorkout).mockResolvedValue({
      id: 'workout-1',
      name: 'Distance rounding',
      num_valid_steps: 2,
      steps: [
        { message_index: 0, duration_type: 1, duration_value: 9921 },
        { message_index: 1, duration_type: 1, duration_value: 160934 },
      ],
    })

    renderWorkoutDetail()

    expect(await screen.findByText('Distance rounding')).toBeInTheDocument()
    expect(stepCells()).toEqual([
      ['325 ft', '—'],
      ['1.00 mi', '—'],
    ])
  })

  it('formats workout step and completed activity distances with selected user units', async () => {
    vi.mocked(fetchWorkout).mockResolvedValue(workout())

    renderWorkoutDetail()

    expect(await screen.findByText('Tempo')).toBeInTheDocument()
    expect(screen.getByText('Pool length: 82 ft')).toBeInTheDocument()
    // Stored as 160934 cm, a little short of a mile.
    expect(screen.getByText('1.00 mi')).toBeInTheDocument()
    expect(screen.getByText('2.0 mi')).toBeInTheDocument()
    expect(screen.queryByText('1.61 km')).not.toBeInTheDocument()
    expect(screen.queryByText('3.2 km')).not.toBeInTheDocument()
  })
})
