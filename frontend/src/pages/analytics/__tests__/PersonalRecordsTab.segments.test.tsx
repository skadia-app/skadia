import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { fetchPersonalRecords } from '@/api/bestEfforts'
import { fetchGlobalTopSegmentPRs, fetchSegmentPRs, type SegmentEffort } from '@/api/segments'
import { i18n } from '@/i18n/i18n'
import { ToastProvider } from '@/lib/toast'
import PersonalRecordsTab from '../PersonalRecordsTab'

vi.mock('@/api/bestEfforts', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/bestEfforts')>()),
  fetchPersonalRecords: vi.fn(),
  fetchExclusions: vi.fn(async () => []),
}))
vi.mock('@/api/segments', () => ({
  fetchSegmentPRs: vi.fn(),
  fetchGlobalTopSegmentPRs: vi.fn(),
}))

vi.mock('@/providers/UserProvider', async importOriginal => ({
  ...(await importOriginal<typeof import('@/providers/UserProvider')>()),
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))

const effort: SegmentEffort = {
  id: 'effort-a',
  segment_id: 'segment-a',
  segment_name: 'Test loop',
  activity_id: 'activity-a',
  started_at: '2026-05-20T12:00:00Z',
  sport_type: 'running',
  elapsed_time_s: 120,
  own_best_time_s: 120,
  personal_rank: 1,
  is_reverse: false,
  is_personal_best: true,
  is_segment_record: false,
}
const times = { efforts: [effort], count: 1 }

beforeEach(() => {
  vi.mocked(fetchPersonalRecords).mockResolvedValue([])
  vi.mocked(fetchSegmentPRs).mockReset().mockResolvedValue({ efforts: [], count: 0 })
  vi.mocked(fetchGlobalTopSegmentPRs).mockReset().mockResolvedValue({ efforts: [], count: 0 })
})

function renderRecords(
  path: string,
  withRecords = false,
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
) {
  if (withRecords) {
    vi.mocked(fetchPersonalRecords).mockResolvedValue([
      {
        id: 'record-a',
        activity_id: 'activity-a',
        category: 'dist_5km',
        sport_group: 'running',
        elapsed_time_s: 1200,
        achieved_at: effort.started_at,
        rank: 1,
      },
    ])
  }
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <ToastProvider>
          <PersonalRecordsTab />
        </ToastProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return client
}

it.each([
  { path: '/', withRecords: false },
  { path: '/', withRecords: true },
  { path: '/?sport=laufen&tab=segmente', withRecords: true },
])('lets a failed first segment request be retried at $path (records: $withRecords)', async ({ path, withRecords }) => {
  vi.mocked(fetchSegmentPRs).mockRejectedValueOnce(new Error('unavailable')).mockResolvedValue(times)
  renderRecords(path, withRecords)

  const alert = await screen.findByRole('alert')
  expect(alert).toHaveTextContent(i18n.t('common.viewLoadError'))
  expect(screen.queryByText(i18n.t('records.emptyStates.noSegmentRecords'))).not.toBeInTheDocument()
  expect(screen.queryByText(i18n.t('records.empty'))).not.toBeInTheDocument()
  expect(fetchGlobalTopSegmentPRs).not.toHaveBeenCalled()

  await userEvent.click(within(alert).getByRole('button', { name: i18n.t('common.retry') }))
  expect(await screen.findByRole('link', { name: /Test loop/ })).toHaveAttribute('href', '/activities/activity-a')
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  expect(fetchGlobalTopSegmentPRs).not.toHaveBeenCalled()

  await userEvent.click(screen.getByRole('button', { name: i18n.t('records.segments.globalTop10') }))
  expect(await screen.findByText(i18n.t('records.segments.emptyGlobal'))).toBeInTheDocument()
  expect(fetchGlobalTopSegmentPRs).toHaveBeenCalledTimes(1)
})

it.each([false, true])('keeps a successful empty segment list unchanged (records: %s)', async withRecords => {
  renderRecords('/?sport=laufen&tab=segmente', withRecords)
  expect(
    await screen.findByText(i18n.t(withRecords ? 'records.emptyStates.noSegmentRecords' : 'records.empty')),
  ).toBeInTheDocument()
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  expect(screen.queryByRole('button', { name: i18n.t('records.segments.globalTop10') })).not.toBeInTheDocument()
  expect(fetchGlobalTopSegmentPRs).not.toHaveBeenCalled()
})

it('keeps already loaded segment times when a background refresh fails', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['segment-prs'], times)
  vi.mocked(fetchSegmentPRs).mockRejectedValue(new Error('unavailable'))
  renderRecords('/', false, client)
  await screen.findByRole('link', { name: /Test loop/ })

  await act(() => client.invalidateQueries({ queryKey: ['segment-prs'] }))
  await waitFor(() => expect(client.getQueryState(['segment-prs'])?.status).toBe('error'))
  expect(screen.getByRole('link', { name: /Test loop/ })).toBeInTheDocument()
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
})
