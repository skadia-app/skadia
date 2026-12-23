import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import { fetchActivityStreams } from '@/api/activities'
import FusionPage from './FusionPage'

const member = (id: string) => ({ activity_id: id, fusion_source_count: 0, sport_type: 'cycling' })

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/components/comparison/MultiTrackMap', () => ({ default: () => null }))
vi.mock('@/components/comparison/StreamChartContainer', () => ({ default: () => null }))
vi.mock('@/api/activities', () => ({
  fetchActivity: vi.fn(async (id: string) => ({ id, sport_type: 'cycling', tags: [] })),
  fetchActivityStreams: vi.fn(async () => []),
}))
vi.mock('@/api/recordingGroups', () => ({
  fetchRecordingGroup: vi.fn(async () => ({ id: 'g', members: [] })),
  fetchRecordingGroupMembers: vi.fn(async () => ['a', 'b', 'joined'].map(member)),
}))

it('selects an activity that joined the group after its members were cached', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } } })
  client.setQueryData(['recording-group-members', 'g'], ['a', 'b'].map(member))
  await client.invalidateQueries({ queryKey: ['recording-group-members', 'g'] })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/fusion?group=g']}>
        <FusionPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  await waitFor(() => expect(fetchActivityStreams).toHaveBeenCalledWith('joined', { values: 'stored' }))
})
