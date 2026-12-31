import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import '@testing-library/jest-dom'
import { act } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import ActivitySegments from './ActivitySegments'
import { fetchActivitySegmentComparison, fetchActivitySegments } from '@/api/segments'
import type { SegmentEffort, SegmentEffortComparison } from '@/api/segments'

vi.mock('@/api/segments', () => ({
  fetchActivitySegments: vi.fn(),
  fetchActivitySegmentComparison: vi.fn(),
}))

vi.mock('react-router-dom', () => ({
  useNavigate: () => vi.fn(),
}))

vi.mock('@/components/SegmentEditorModal', () => ({
  default: ({ mode, onSuccess }: { mode: string; onSuccess: (created: { id: string }) => void }) => (
    <button type="button" data-mode={mode} onClick={() => onSuccess({ id: 'segment-1' })}>
      Mock segment save
    </button>
  ),
}))

import '@/i18n/i18n'

describe('ActivitySegments', () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  it('does not refetch activity segment efforts immediately after creating a segment', async () => {
    vi.mocked(fetchActivitySegments).mockResolvedValue([])
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    render(
      <QueryClientProvider client={queryClient}>
        <ActivitySegments
          activityId="activity-1"
          streams={[
            { time: '2026-05-20T12:00:00Z', lat: 48.1, lng: 11.1 },
            { time: '2026-05-20T12:00:10Z', lat: 48.2, lng: 11.2 },
          ]}
        />
      </QueryClientProvider>,
    )

    await screen.findByRole('button', { name: /Segment erstellen/i })

    await userEvent.click(screen.getByRole('button', { name: /Segment erstellen/i }))
    await userEvent.click(screen.getByRole('button', { name: 'Mock segment save' }))

    await waitFor(() => {
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['segments'] })
    })
    expect(invalidateSpy).not.toHaveBeenCalledWith({ queryKey: ['activity-segments', 'activity-1'] })
  })

  it('silently polls activity segment efforts after creating a segment', async () => {
    vi.mocked(fetchActivitySegments).mockResolvedValue([])
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const refetchSpy = vi.spyOn(queryClient, 'refetchQueries').mockResolvedValue()

    render(
      <QueryClientProvider client={queryClient}>
        <ActivitySegments
          activityId="activity-1"
          streams={[
            { time: '2026-05-20T12:00:00Z', lat: 48.1, lng: 11.1 },
            { time: '2026-05-20T12:00:10Z', lat: 48.2, lng: 11.2 },
          ]}
        />
      </QueryClientProvider>,
    )

    await screen.findByRole('button', { name: /Segment erstellen/i })

    fireEvent.click(screen.getByRole('button', { name: /Segment erstellen/i }))
    vi.useFakeTimers()
    fireEvent.click(screen.getByRole('button', { name: 'Mock segment save' }))

    expect(refetchSpy).not.toHaveBeenCalledWith({
      queryKey: ['activity-segments', 'activity-1'],
      type: 'active',
    })

    await act(async () => {
      vi.advanceTimersByTime(1_000)
    })

    expect(refetchSpy).toHaveBeenCalledWith({
      queryKey: ['activity-segments', 'activity-1'],
      type: 'active',
    })
  })

  it.each([
    ['Segment erstellen', 'track'],
    ['Runde anlegen', 'lap'],
  ])('opens the editor with "%s" in mode %s', async (button, mode) => {
    vi.mocked(fetchActivitySegments).mockResolvedValue([])
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ActivitySegments
          activityId="activity-1"
          streams={[
            { time: '2026-05-20T12:00:00Z', lat: 48.1, lng: 11.1 },
            { time: '2026-05-20T12:00:10Z', lat: 48.2, lng: 11.2 },
          ]}
        />
      </QueryClientProvider>,
    )
    await userEvent.click(await screen.findByRole('button', { name: button }))
    expect(screen.getByRole('button', { name: 'Mock segment save' })).toHaveAttribute('data-mode', mode)
  })

  it('labels checkpoint course hits distinctly and shows no direction for checkpoint or lap courses', async () => {
    vi.mocked(fetchActivitySegments).mockResolvedValue([
      {
        id: 'effort-1',
        segment_id: 'segment-1',
        activity_id: 'activity-1',
        started_at: '2026-05-20T12:00:00Z',
        elapsed_time_s: 120,
        is_reverse: false,
        sport_type: 'ride',
        rank_overall: 1,
        is_personal_best: true,
        is_segment_record: true,
        segment_name: 'Freie Linie',
        segment_type: 'standard',
        course_kind: 'checkpoint_sequence',
        control_summary: { control_count: 3, required_control_count: 3, primitive_kinds: ['point'] },
      },
      {
        id: 'effort-2',
        segment_id: 'segment-2',
        activity_id: 'activity-1',
        started_at: '2026-05-20T12:05:00Z',
        elapsed_time_s: 200,
        is_reverse: false,
        sport_type: 'cycling',
        is_personal_best: false,
        is_segment_record: false,
        segment_name: 'Stadtpark-Runde',
        segment_type: 'lap',
        course_kind: 'line',
      },
      {
        id: 'effort-3',
        segment_id: 'segment-3',
        activity_id: 'activity-1',
        started_at: '2026-05-20T12:10:00Z',
        elapsed_time_s: 180,
        is_reverse: false,
        sport_type: 'cycling',
        is_personal_best: false,
        is_segment_record: false,
        segment_name: 'Bergstraße',
        segment_type: 'standard',
        course_kind: 'line',
      },
      {
        id: 'effort-4',
        segment_id: 'segment-4',
        activity_id: 'activity-1',
        started_at: '2026-05-20T12:15:00Z',
        elapsed_time_s: 150,
        is_reverse: true,
        sport_type: 'cycling',
        is_personal_best: false,
        is_segment_record: false,
        segment_name: 'Talweg',
        segment_type: 'trail',
        course_kind: 'line',
      },
    ])
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })

    render(
      <QueryClientProvider client={queryClient}>
        <ActivitySegments activityId="activity-1" />
      </QueryClientProvider>,
    )

    expect(await screen.findByText('Freie Linie')).toBeInTheDocument()
    expect(screen.getByText('Checkpoint-Kurs absolviert')).toBeInTheDocument()
    expect(screen.queryByText('Absolviert')).not.toBeInTheDocument()
    expect(screen.getByText('Streckenrichtung')).toBeInTheDocument()
    expect(screen.getByText('Gegenrichtung')).toBeInTheDocument()
    expect(screen.queryByText(/Normal/)).not.toBeInTheDocument()
    expect(screen.queryByText(/Umgekehrt/)).not.toBeInTheDocument()
    const directions = screen
      .getAllByRole('row')
      .slice(1)
      .map(tableRow => within(tableRow).getAllByRole('cell').at(-1)!)
    expect(directions.map(cell => within(cell).queryByText('–') !== null)).toEqual([true, true, false, false])
  })
})

function effort(id: string, elapsed: number, values: Partial<SegmentEffort> = {}): SegmentEffort {
  return {
    id,
    segment_id: `segment-${id}`,
    activity_id: 'activity-1',
    started_at: '2026-05-20T12:00:00Z',
    elapsed_time_s: elapsed,
    is_reverse: false,
    sport_type: 'cycling',
    is_personal_best: values.personal_rank === 1,
    is_segment_record: false,
    segment_name: `Segment ${id}`,
    segment_type: 'standard',
    course: { current: true },
    ...values,
  }
}

function entry(id: string, best: number, people: number, place?: number): SegmentEffortComparison {
  return { effort_id: id, best_time_s: best, participant_count: people, place }
}

function show(efforts: SegmentEffort[], comparison?: () => Promise<SegmentEffortComparison[] | null>) {
  vi.mocked(fetchActivitySegments).mockResolvedValue(efforts)
  vi.mocked(fetchActivitySegmentComparison).mockReset()
  if (comparison) vi.mocked(fetchActivitySegmentComparison).mockImplementation(comparison)
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <ActivitySegments activityId="activity-1" />
    </QueryClientProvider>,
  )
  return queryClient
}

async function row(name: string) {
  const cell = await screen.findByText(name)
  return within(cell.closest('tr')!)
}

describe('places of the times of an activity', () => {
  it('shows the own standing, the gap to the best time of everyone and the place of the own entry', async () => {
    show(
      [
        effort('a', 48, { own_best_time_s: 48, personal_rank: 1 }),
        effort('b', 50, { own_best_time_s: 48, personal_rank: 2 }),
        effort('c', 50, { own_best_time_s: 48, personal_rank: 3 }),
        effort('d', 61, { own_best_time_s: 48 }),
      ],
      async () => [entry('a', 48, 2, 1), entry('b', 48, 2), entry('c', 48, 2), entry('d', 48, 2)],
    )

    const best = await row('Segment a')
    expect(best.getByText('Beste eigene')).toBeInTheDocument()
    expect(await best.findByText('Rekord')).toBeInTheDocument()
    expect(best.getByText('Platz 1 von 2 Personen')).toBeInTheDocument()
    expect(best.queryByText(/^[+−]/)).toBeNull()

    const second = await row('Segment b')
    expect(second.getByText('Zweitbeste eigene')).toBeInTheDocument()
    expect(second.getAllByText('+0:02')).toHaveLength(2)
    expect(second.queryByText(/Platz/)).toBeNull()
    expect(second.queryByText('Rekord')).toBeNull()

    expect((await row('Segment c')).getByText('Drittbeste eigene')).toBeInTheDocument()
    const further = await row('Segment d')
    expect(further.queryByText(/eigene$/)).toBeNull()
    expect(further.getAllByText('+0:13')).toHaveLength(2)
  })

  it('gives a faster time that does not count among everyone a negative gap and no place', async () => {
    show(
      [
        effort('private', 45, { own_best_time_s: 45, personal_rank: 1 }),
        effort('public', 48, { own_best_time_s: 45, personal_rank: 2 }),
      ],
      async () => [entry('private', 46, 2), entry('public', 46, 2, 2)],
    )

    const faster = await row('Segment private')
    expect(await faster.findByText('−0:01')).toBeInTheDocument()
    expect(faster.queryByText('Rekord')).toBeNull()
    expect(faster.queryByText(/Platz/)).toBeNull()

    const listed = await row('Segment public')
    expect(listed.getByText('+0:03')).toBeInTheDocument()
    expect(listed.getByText('+0:02')).toBeInTheDocument()
    expect(listed.getByText('Platz 2 von 2 Personen')).toBeInTheDocument()
  })

  it('gives an equal time of a later rider the gap zero and the second place', async () => {
    show([effort('a', 48, { own_best_time_s: 48, personal_rank: 1 })], async () => [entry('a', 48, 2, 2)])

    const equal = await row('Segment a')
    expect(await equal.findByText('+0:00')).toBeInTheDocument()
    expect(equal.getByText('Platz 2 von 2 Personen')).toBeInTheDocument()
    expect(equal.queryByText('Rekord')).toBeNull()
  })

  it('leaves the comparison empty without an entry and puts a dash at a time that counts in no ranking', async () => {
    show(
      [effort('alone', 48, { own_best_time_s: 48, personal_rank: 1 }), effort('uncounted', 50, { course: undefined })],
      async () => [],
    )

    const alone = await row('Segment alone')
    expect(alone.getByText('Beste eigene')).toBeInTheDocument()
    await waitFor(() => expect(fetchActivitySegmentComparison).toHaveBeenCalledWith('activity-1'))
    await waitFor(() => expect(alone.queryByTestId('comparison-placeholder')).toBeNull())
    expect(alone.queryByText(/Platz|Rekord|^[+−]/)).toBeNull()
    expect(alone.queryAllByText('–')).toHaveLength(0)

    const uncounted = await row('Segment uncounted')
    expect(uncounted.getAllByText('–')).toHaveLength(2)
    expect(uncounted.queryByText(/eigene$/)).toBeNull()
  })

  it('keeps times and own standing usable while the comparison is slow', async () => {
    show([effort('a', 48, { own_best_time_s: 48, personal_rank: 1 })], () => new Promise(() => {}))

    const slow = await row('Segment a')
    expect(slow.getByText('0:48')).toBeInTheDocument()
    expect(slow.getByText('Beste eigene')).toBeInTheDocument()
    expect(slow.getByTestId('comparison-placeholder')).toHaveAttribute('aria-hidden', 'true')
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('announces the loading comparison once for all rows', async () => {
    let answer: (rows: SegmentEffortComparison[]) => void = () => {}
    show(
      [
        effort('a', 48, { own_best_time_s: 48, personal_rank: 1 }),
        effort('b', 50, { own_best_time_s: 48, personal_rank: 2 }),
      ],
      () => new Promise(resolve => (answer = resolve)),
    )

    await waitFor(() => expect(screen.getAllByTestId('comparison-placeholder')).toHaveLength(2))
    expect(screen.getAllByRole('status')).toHaveLength(1)
    expect(screen.getByRole('status')).toHaveTextContent('Vergleich mit anderen wird geladen')

    await act(async () => answer([entry('a', 48, 2, 1), entry('b', 48, 2)]))
    expect(await screen.findByText('Rekord')).toBeInTheDocument()
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
    expect(screen.queryByTestId('comparison-placeholder')).toBeNull()
  })

  it('names a failed comparison as an error and loads it again on request', async () => {
    let fail = true
    show([effort('a', 48, { own_best_time_s: 48, personal_rank: 1 })], async () => {
      if (fail) throw new Error('unavailable')
      return [entry('a', 48, 3, 1)]
    })

    const failed = await row('Segment a')
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('Der Vergleich mit anderen konnte nicht geladen werden.')
    expect(failed.getByText('0:48')).toBeInTheDocument()
    expect(failed.getByText('Beste eigene')).toBeInTheDocument()
    expect(failed.queryByText(/Platz|Rekord/)).toBeNull()

    fail = false
    await userEvent.click(within(alert).getByRole('button', { name: 'Erneut versuchen' }))
    expect(await failed.findByText('Platz 1 von 3 Personen')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('shows no comparison and no error where the server has none', async () => {
    show([effort('a', 48, { own_best_time_s: 48, personal_rank: 1 })], async () => null)

    const plain = await row('Segment a')
    await waitFor(() => expect(plain.queryByTestId('comparison-placeholder')).toBeNull())
    expect(plain.getByText('Beste eigene')).toBeInTheDocument()
    expect(plain.queryByText(/Platz|Rekord/)).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('never shows the stored ranks of an older server and does not ask it for a comparison', async () => {
    show([
      effort('a', 48, {
        course: undefined,
        rank_overall: 1,
        personal_rank: 1,
        is_personal_best: true,
        is_segment_record: true,
      }),
    ])

    const stored = await row('Segment a')
    expect(stored.getByText('0:48')).toBeInTheDocument()
    expect(stored.queryByText(/Platz|Rekord|eigene$|#1/)).toBeNull()
    expect(stored.getAllByText('–')).toHaveLength(2)
    expect(fetchActivitySegmentComparison).not.toHaveBeenCalled()
  })

  it('shows no place for a time the comparison does not know', async () => {
    show([effort('new', 48, { own_best_time_s: 48, personal_rank: 1 })], async () => [entry('replaced', 48, 2, 1)])

    const rematched = await row('Segment new')
    await waitFor(() => expect(rematched.queryByTestId('comparison-placeholder')).toBeNull())
    expect(rematched.getByText('Beste eigene')).toBeInTheDocument()
    expect(rematched.queryByText(/Platz|Rekord/)).toBeNull()
  })

  it('reloads the comparison together with the times', async () => {
    const queryClient = show([effort('a', 48, { own_best_time_s: 48, personal_rank: 1 })], async () => [
      entry('a', 48, 2, 1),
    ])
    await (await row('Segment a')).findByText('Rekord')
    expect(fetchActivitySegments).toHaveBeenCalledTimes(1)

    await act(() => queryClient.invalidateQueries({ queryKey: ['activity-segments', 'activity-1'] }))

    expect(fetchActivitySegments).toHaveBeenCalledTimes(2)
    expect(fetchActivitySegmentComparison).toHaveBeenCalledTimes(2)
  })

  it('names the course of a time on an earlier course', async () => {
    show(
      [
        effort('dated', 48, {
          own_best_time_s: 48,
          course: {
            current: false,
            periods: [{ from: null, until: '2026-12-01T00:00:00' }],
            version_starts: [null, '2026-12-01T00:00:00'],
          },
        }),
        effort('undated', 50, { own_best_time_s: 50, course: { current: false } }),
        effort('today', 52, { own_best_time_s: 52 }),
      ],
      async () => [],
    )

    expect((await row('Segment dated')).getByText('bis 30.11.2026')).toBeInTheDocument()
    expect((await row('Segment undated')).getByText('Frühere Strecke')).toBeInTheDocument()
    expect((await row('Segment today')).queryByText(/Frühere|bis/)).toBeNull()
  })

  it('keeps name, time, direction and own standing of a segment the rider no longer sees', async () => {
    show(
      [
        effort('hidden', 48, {
          segment_hidden: true,
          course: undefined,
          course_kind: 'line',
          own_best_time_s: 48,
          personal_rank: 1,
        }),
      ],
      async () => [entry('hidden', 40, 5, 3)],
    )

    const hidden = await row('Segment hidden')
    expect(hidden.getByText('0:48')).toBeInTheDocument()
    expect(hidden.getByText('Beste eigene')).toBeInTheDocument()
    expect(hidden.getByText('Streckenrichtung')).toBeInTheDocument()
    expect(hidden.queryByRole('button')).toBeNull()
    expect(hidden.queryByText(/Platz|Rekord|^[+−]/)).toBeNull()
    expect(fetchActivitySegmentComparison).not.toHaveBeenCalled()
  })
})
