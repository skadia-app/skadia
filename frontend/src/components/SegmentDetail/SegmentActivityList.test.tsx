import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import '@/i18n/i18n'
import type { Segment } from '@/api/segments'
import { SegmentActivityList } from './SegmentActivityList'

const performance = (id: string, activityId: string) => ({
  id,
  activity_id: activityId,
  elapsed_time_s: 600,
  moving_time_s: 600,
  started_at: '2026-05-20T12:00:00Z',
  sport_type: 'cycling',
  title: `Fahrt ${id}`,
  is_reverse: false,
})

vi.mock('@/api/client', () => ({
  apiClient: vi.fn(async () => ({
    performances: [performance('1', 'a'), performance('2', 'a'), performance('3', 'b')],
  })),
}))

function renderList(segment?: Partial<Segment>) {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <SegmentActivityList segmentId="segment-1" segment={segment as Segment} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

it('counts an activity with several laps once', async () => {
  renderList()
  expect(await screen.findAllByRole('button', { name: /Fahrt/ })).toHaveLength(3)
  expect(screen.getByText('2 Aktivitäten')).toBeInTheDocument()
})

it('offers no direction for a lap course, also for one stored with both directions', async () => {
  const view = renderList({ bidirectional: true, segment_type: 'standard' })
  await screen.findAllByRole('button', { name: /Fahrt/ })
  const withDirections = screen.getAllByRole('button').length
  view.unmount()
  renderList({ bidirectional: true, segment_type: 'lap' })
  await screen.findAllByRole('button', { name: /Fahrt/ })
  expect(screen.getAllByRole('button')).toHaveLength(withDirections - 3)
})
