import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import '@testing-library/jest-dom/vitest'
import { fetchActivityStreams } from '@/api/activities'
import { fetchRecordingGroupMembers } from '@/api/recordingGroups'
import { i18n } from '@/i18n/i18n'
import type { RecordingGroupMember } from '@/api/types'
import FusionPage from './FusionPage'

const member = (id: string, fusion_source_count = 0) =>
  ({
    activity_id: id,
    fusion_source_count,
    sport_type: 'cycling',
    source_device: `Device ${id}`,
  }) as RecordingGroupMember

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/components/comparison/MultiTrackMap', () => ({ default: () => null }))
vi.mock('@/components/comparison/StreamChartContainer', () => ({ default: () => null }))
vi.mock('@/api/activities', () => ({
  fetchActivityStreams: vi.fn(async () => []),
}))
vi.mock('@/api/recordingGroups', () => ({
  fetchRecordingGroup: vi.fn(async () => ({ id: 'g', members: [] })),
  fetchRecordingGroupMembers: vi.fn(),
}))

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(fetchRecordingGroupMembers).mockResolvedValue(['a', 'b', 'joined'].map(id => member(id)))
})

function renderPage(entry: string, client = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[entry]}>
        <FusionPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

it('selects an activity that joined the group after its members were cached', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } } })
  client.setQueryData(
    ['recording-group-members', 'g'],
    ['a', 'b'].map(id => member(id)),
  )
  await client.invalidateQueries({ queryKey: ['recording-group-members', 'g'] })
  renderPage('/fusion?group=g', client)
  await waitFor(() => expect(fetchActivityStreams).toHaveBeenCalledWith('joined', { values: 'stored' }))
})

it.each(['/fusion', '/fusion?ids=a,b'])('explains the way over the recording groups for %s', async entry => {
  renderPage(entry)
  expect(screen.getByText(i18n.t('workshopOperations.fusion.failures.fusion_group_required'))).toBeInTheDocument()
  expect(screen.getByRole('link', { name: i18n.t('workshopOperations.fusionQueue.title') })).toHaveAttribute(
    'href',
    '/workshop/fusion',
  )
  expect(fetchRecordingGroupMembers).not.toHaveBeenCalled()
  expect(fetchActivityStreams).not.toHaveBeenCalled()
})

it('offers only recordings that are not yet part of a fusion', async () => {
  vi.mocked(fetchRecordingGroupMembers).mockResolvedValue([member('a'), member('used', 1), member('result')])
  renderPage('/fusion?group=g')
  await waitFor(() => expect(fetchActivityStreams).toHaveBeenCalledWith('result', { values: 'stored' }))
  expect(fetchActivityStreams).not.toHaveBeenCalledWith('used', expect.anything())
  expect(screen.getAllByRole('option').map(option => option.getAttribute('value'))).toEqual(['a', 'result'])
  expect(screen.queryByRole('button', { name: i18n.t('workshopOperations.fusion.addSource') })).not.toBeInTheDocument()
})

it('says why a group with fewer than two such recordings has nothing to fuse', async () => {
  vi.mocked(fetchRecordingGroupMembers).mockResolvedValue([member('a', 1), member('b', 2), member('result')])
  renderPage('/fusion?group=g')
  expect(await screen.findByText(i18n.t('workshopOperations.fusion.tooFewSources'))).toBeInTheDocument()
  expect(screen.queryByRole('button', { name: i18n.t('workshopOperations.fusion.merge') })).not.toBeInTheDocument()
  expect(fetchActivityStreams).not.toHaveBeenCalled()
})
