import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { expect, it, vi } from 'vitest'

import { fetchExclusions, removeExclusion } from '@/api/bestEfforts'
import { fetchSegmentPRs } from '@/api/segments'
import { ToastContainer } from '@/components/Toast'
import { i18n } from '@/i18n/i18n'
import { fmtDateTimeMedium } from '@/lib/format'
import { ToastProvider } from '@/lib/toast'
import PersonalRecordsTab from '../PersonalRecordsTab'

vi.mock('@/api/bestEfforts', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/bestEfforts')>()),
  fetchPersonalRecords: vi.fn(async () => []),
  fetchExclusions: vi.fn(),
  removeExclusion: vi.fn(async () => {}),
}))

vi.mock('@/api/segments', () => ({
  fetchSegmentPRs: vi.fn(async () => ({ efforts: [] })),
  fetchGlobalTopSegmentPRs: vi.fn(async () => ({ efforts: [] })),
}))

const activity = {
  activity_id: 'activity-a',
  started_at: '2025-03-04T10:12:00Z',
}
const allRecords = { ...activity, category: '__all__' }
const distance = { ...activity, category: 'dist_5km', created_at: '2026-03-04T09:30:00Z' }

function renderRecords(path = '/') {
  const client = new QueryClient()
  client.setQueryData(['activity', activity.activity_id], {})
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <ToastProvider>
          <PersonalRecordsTab />
          <ToastContainer />
        </ToastProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return client
}

it.each(['/', '/?sport=laufen&tab=segmente'])(
  'keeps segment times visible without any personal records at %s',
  async path => {
    vi.mocked(fetchExclusions).mockResolvedValue([allRecords])
    vi.mocked(fetchSegmentPRs).mockResolvedValueOnce({
      count: 1,
      efforts: [
        {
          ...activity,
          id: 'effort-a',
          segment_id: 'segment-a',
          segment_name: 'Test loop',
          sport_type: 'running',
          elapsed_time_s: 120,
          is_reverse: false,
          is_personal_best: true,
          is_segment_record: false,
        },
      ],
    })
    renderRecords(path)
    expect(await screen.findByRole('link', { name: /Test loop/ })).toHaveAttribute('href', '/activities/activity-a')
    expect(screen.queryByText(i18n.t('records.empty'))).not.toBeInTheDocument()
  },
)

it.each([
  { removed: allRecords, remaining: distance },
  { removed: distance, remaining: allRecords },
])('removes only the selected exclusion $removed.category on the same activity', async ({ removed, remaining }) => {
  const user = userEvent.setup()
  vi.mocked(fetchExclusions).mockResolvedValueOnce([allRecords, distance]).mockResolvedValue([remaining])
  const client = renderRecords()
  await screen.findByText(i18n.t('records.empty'))
  await user.click(screen.getByRole('button', { name: new RegExp(i18n.t('records.tabs.excluded')) }))
  const area = i18n.t('counting.areas.records.label')
  const label = removed === allRecords ? area : '5 km'
  const otherLabel = removed === allRecords ? '5 km' : area
  const activityName = i18n.t('records.excluded.activityShort', { id: activity.activity_id.slice(0, 8) })
  const name = `${i18n.t('records.excluded.reinclude')} ${fmtDateTimeMedium(activity.started_at)} ${activityName} ${label}`
  const button = await screen.findByRole('button', { name })
  expect(screen.queryByText('__all__')).not.toBeInTheDocument()
  await user.click(button)
  await waitFor(() => expect(button).not.toBeInTheDocument())
  expect(removeExclusion).toHaveBeenLastCalledWith(activity.activity_id, removed.category)
  expect(screen.getByText(otherLabel)).toBeInTheDocument()
  expect(screen.getByRole('alert')).toHaveTextContent(i18n.t('records.toasts.reincluded', { category: label }))
  expect(client.getQueryState(['activity', activity.activity_id])?.isInvalidated).toBe(removed === allRecords)
})
