import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { getFusionQueue, type FusionQueueEntry } from '@/api/importWizard'
import { addGroupMember, createRecordingGroup, fetchRecordingGroups } from '@/api/recordingGroups'
import { i18n } from '@/i18n/i18n'
import FusionQueuePage from './FusionQueuePage'

const addToast = vi.fn()
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/components/DuplicateReviewPanel', () => ({ default: () => null }))
vi.mock('@/api/recordingGroups', () => ({
  fetchRecordingGroups: vi.fn(async () => []),
  createRecordingGroup: vi.fn(async () => ({ id: 'new-group' })),
  addGroupMember: vi.fn(async () => undefined),
}))
vi.mock('@/api/importWizard', () => ({
  getFusionQueue: vi.fn(),
  dismissFusionCandidate: vi.fn(),
  rescanFusionQueue: vi.fn(),
}))

const queueEntry: FusionQueueEntry = {
  activity_id_a: 'activity-a',
  activity_id_b: 'activity-b',
  title_a: 'Morning Ride',
  title_b: 'Device Track',
  started_at_a: '2026-05-31T08:00:00Z',
  started_at_b: '2026-05-31T08:01:00Z',
  sport_type_a: 'cycling',
  sport_type_b: 'cycling',
  sub_type_a: 'road',
  sub_type_b: 'road',
  is_electric_a: false,
  is_electric_b: false,
  is_indoor_a: false,
  is_indoor_b: false,
  is_virtual_a: false,
  is_virtual_b: false,
  distance_m_a: 1609.344,
  distance_m_b: 804.672,
  overlap_percent: 98.4,
  field_richness_a: 3,
  field_richness_b: 2,
  time_diff_sec: 60,
  source_device_a: 'Device A',
  source_a: 'fit',
  original_file_format_a: 'fit',
  source_device_b: 'Device B',
  source_b: 'fit',
  original_file_format_b: 'fit',
  group_id_a: null,
  group_id_b: null,
}

type Groups = Pick<FusionQueueEntry, 'group_id_a' | 'group_id_b'>
const queueOf = (...items: FusionQueueEntry[]) => ({ items, computing: false }) as never

async function renderQueue(
  groups: Groups,
  reload: Promise<never> = Promise.resolve(queueOf()),
  ...others: FusionQueueEntry[]
) {
  vi.mocked(getFusionQueue)
    .mockReset()
    .mockResolvedValueOnce(queueOf({ ...queueEntry, ...groups }, ...others))
    .mockReturnValue(reload)
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <FusionQueuePage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  await screen.findByText('Morning Ride')
}

const groupOnly = () => i18n.t('workshopOperations.fusionQueue.groupOnly')
const addOnly = () => i18n.t('fusionGroupContext.groupOnly')

describe('FusionQueuePage grouping', () => {
  beforeEach(() => vi.clearAllMocks())

  it('groups two activities without a fusion and refreshes the lists', async () => {
    await renderQueue({ group_id_a: null, group_id_b: null })
    fireEvent.click(screen.getByRole('button', { name: groupOnly() }))

    await waitFor(() => expect(screen.queryByText('Morning Ride')).not.toBeInTheDocument())
    expect(createRecordingGroup).toHaveBeenCalledWith(['activity-a', 'activity-b'])
    expect(addGroupMember).not.toHaveBeenCalled()
    expect(fetchRecordingGroups).toHaveBeenCalledTimes(2)
    expect(addToast).toHaveBeenCalledWith({ type: 'success', title: i18n.t('fusionGroupContext.toasts.grouped') })
  })

  it('offers nothing for the pair until the queue is reloaded', async () => {
    let reload = (_queue: never) => {}
    await renderQueue(
      { group_id_a: null, group_id_b: null },
      new Promise(resolve => {
        reload = resolve
      }),
    )
    const buttons = [groupOnly(), 'merge', 'dismiss'].map((name, i) =>
      screen.getByRole('button', { name: i === 0 ? name : i18n.t(`workshopOperations.fusionQueue.${name}`) }),
    )
    fireEvent.click(buttons[0])
    await waitFor(() => expect(getFusionQueue).toHaveBeenCalledTimes(2))
    for (const button of buttons) expect(button).toBeDisabled()
    fireEvent.click(buttons[0])
    expect(createRecordingGroup).toHaveBeenCalledTimes(1)

    reload(queueOf())
    await waitFor(() => expect(screen.queryByText('Morning Ride')).not.toBeInTheDocument())
    expect(getFusionQueue).toHaveBeenCalledTimes(2)
  })

  it('offers nothing for the other pairs of the trip until then either', async () => {
    const other = { ...queueEntry, activity_id_a: 'activity-b', activity_id_b: 'activity-c', title_a: 'Third Track' }
    await renderQueue({ group_id_a: null, group_id_b: null }, new Promise(() => {}), other)
    const buttons = screen.getAllByRole('button', { name: groupOnly() })
    expect(buttons).toHaveLength(2)
    fireEvent.click(buttons[0])
    await waitFor(() => expect(buttons[1]).toBeDisabled())
    fireEvent.click(buttons[1])
    expect(createRecordingGroup).toHaveBeenCalledTimes(1)
  })

  it('offers the pair again when it could not be grouped', async () => {
    vi.mocked(createRecordingGroup).mockRejectedValueOnce(new ApiError(409, '', { status: 409, code: 'fusion_busy' }))
    await renderQueue({ group_id_a: null, group_id_b: null }, Promise.resolve(queueOf(queueEntry)))
    const button = screen.getByRole('button', { name: groupOnly() })
    fireEvent.click(button)
    await waitFor(() => expect(addToast).toHaveBeenCalled())
    await waitFor(() => expect(button).toBeEnabled())
  })

  it('offers nothing for a pair within one group', async () => {
    await renderQueue({ group_id_a: 'group-1', group_id_b: 'group-1' })
    const rescan = screen.getByRole('button', { name: i18n.t('workshopOperations.fusionQueue.rescan') })
    expect(screen.getAllByRole('button')).toEqual([rescan])
  })

  it('adds the other activity to an existing group', async () => {
    await renderQueue({ group_id_a: null, group_id_b: 'group-1' })
    fireEvent.click(screen.getByRole('button', { name: addOnly() }))

    await waitFor(() => expect(addGroupMember).toHaveBeenCalledWith('group-1', 'activity-a'))
    expect(createRecordingGroup).not.toHaveBeenCalled()
  })

  it('offers no grouping across two groups', async () => {
    await renderQueue({ group_id_a: 'group-1', group_id_b: 'group-2' })
    expect(screen.queryByRole('button', { name: groupOnly() })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: addOnly() })).not.toBeInTheDocument()
  })

  it('explains a conflict and reloads the outdated list', async () => {
    vi.mocked(createRecordingGroup).mockRejectedValueOnce(new ApiError(409, '', { status: 409 }))
    await renderQueue({ group_id_a: null, group_id_b: null })
    fireEvent.click(screen.getByRole('button', { name: groupOnly() }))

    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          message: i18n.t('fusionGroupContext.toasts.alreadyInOtherGroupMessage'),
        }),
      ),
    )
    await waitFor(() => expect(screen.queryByText('Morning Ride')).not.toBeInTheDocument())
  })
})
