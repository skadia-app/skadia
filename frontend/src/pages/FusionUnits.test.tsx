import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { i18n } from '@/i18n/i18n'
import { ToastProvider } from '@/lib/toast'
import type { FusionQueueEntry } from '@/api/importWizard'
import { ToastContainer } from '@/components/Toast'
import type { RecordingGroup, RecordingGroupMember } from '@/api/types'
import FusionPage from './FusionPage'
import FusionQueuePage from './FusionQueuePage'

const mocks = vi.hoisted(() => ({
  fetchRecordingGroups: vi.fn(),
  fetchRecordingGroup: vi.fn(),
  fetchRecordingGroupMembers: vi.fn(),
  getFusionQueue: vi.fn(),
  dismissFusionCandidate: vi.fn(),
  rescanFusionQueue: vi.fn(),
  fetchActivity: vi.fn(),
  fetchActivityStreams: vi.fn(),
  executeFusionMerge: vi.fn(),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'imperial' }),
}))

vi.mock('@/api/recordingGroups', () => ({
  fetchRecordingGroups: mocks.fetchRecordingGroups,
  fetchRecordingGroup: mocks.fetchRecordingGroup,
  fetchRecordingGroupMembers: mocks.fetchRecordingGroupMembers,
}))

vi.mock('@/api/importWizard', () => ({
  getFusionQueue: mocks.getFusionQueue,
  dismissFusionCandidate: mocks.dismissFusionCandidate,
  rescanFusionQueue: mocks.rescanFusionQueue,
}))

vi.mock('@/api/activities', () => ({
  fetchActivity: mocks.fetchActivity,
  fetchActivityStreams: mocks.fetchActivityStreams,
}))

vi.mock('@/api/fusion', () => ({
  executeFusionMerge: mocks.executeFusionMerge,
}))

vi.mock('@/components/DuplicateReviewPanel', () => ({
  default: () => <div data-testid="duplicate-review-panel" />,
}))

vi.mock('@/components/fusion/FusionGroupContextDialog', () => ({
  default: () => <div data-testid="fusion-group-context-dialog" />,
}))

vi.mock('@/components/comparison/MultiTrackMap', () => ({
  default: () => <div data-testid="multi-track-map" />,
}))

vi.mock('@/components/comparison/StreamChartContainer', () => ({
  default: () => <div data-testid="stream-chart-container" />,
}))

vi.mock('@/components/fusion/FusionFieldTable', () => ({
  FUSION_FIELDS: {
    GPS: 'gps',
    HR: 'heart_rate',
    POWER: 'power',
    ALTITUDE: 'altitude',
    CADENCE: 'cadence',
    TEMPERATURE: 'temperature',
  },
  default: () => <div data-testid="fusion-field-table" />,
}))

function wrapper(initialEntry = '/workshop/fusion') {
  return function TestWrapper({ children }: { children: ReactNode }) {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })
    return (
      <MemoryRouter initialEntries={[initialEntry]}>
        <ToastProvider>
          <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
        </ToastProvider>
      </MemoryRouter>
    )
  }
}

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
  overlap_percent: 98.44,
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

const groupMembers: RecordingGroupMember[] = [
  {
    activity_id: 'activity-a',
    is_fused: false,
    fusion_source_count: 0,
    is_primary: true,
    title: 'Morning Ride',
    display_title: 'Morning Ride',
    title_auto: null,
    started_at: '2026-05-31T08:00:00Z',
    sport_type: 'cycling',
    sub_type: 'road',
    is_electric: false,
    is_indoor: false,
    is_virtual: false,
    distance_m: 1609.344,
    elapsed_time_s: 3600,
    field_richness: 3,
    source_device: 'Device A',
    source: 'fit',
    recording_device_name: null,
    original_file_format: 'fit',
    has_gps: true,
    elevation_gain_m: 100,
    elevation_loss_m: 100,
  },
  {
    activity_id: 'activity-b',
    is_fused: false,
    fusion_source_count: 0,
    is_primary: false,
    title: 'Device Track',
    display_title: 'Device Track',
    title_auto: null,
    started_at: '2026-05-31T08:01:00Z',
    sport_type: 'cycling',
    sub_type: 'road',
    is_electric: false,
    is_indoor: false,
    is_virtual: false,
    distance_m: 3218.688,
    elapsed_time_s: 3700,
    field_richness: 2,
    source_device: 'Device B',
    source: 'fit',
    recording_device_name: null,
    original_file_format: 'fit',
    has_gps: true,
    elevation_gain_m: 90,
    elevation_loss_m: 90,
  },
]

const recordingGroup: RecordingGroup = {
  id: 'group-1',
  user_id: 'user-1',
  primary_activity_id: 'activity-a',
  primary_choice: 'auto',
  sport_type: 'cycling',
  sub_type: 'road',
  is_electric: false,
  is_indoor: false,
  is_virtual: false,
  created_at: '2026-05-31T08:00:00Z',
  confirmed: false,
  members: groupMembers,
}

describe('Fusion unit formatting', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.fetchRecordingGroups.mockResolvedValue([])
    mocks.fetchRecordingGroup.mockResolvedValue(recordingGroup)
    mocks.fetchRecordingGroupMembers.mockResolvedValue(groupMembers)
    mocks.getFusionQueue.mockResolvedValue({ items: [queueEntry], computing: false })
    mocks.fetchActivity.mockResolvedValue(null)
    mocks.fetchActivityStreams.mockResolvedValue([])
  })

  it('formats fusion queue candidate distances with the active unit preference', async () => {
    render(<FusionQueuePage />, { wrapper: wrapper() })

    expect(await screen.findByText(content => content.includes('1.0 mi'))).toBeInTheDocument()
    expect(screen.getByText(content => content.includes('2,640 ft'))).toBeInTheDocument()
    expect(screen.queryByText(content => content.includes('1.6 km'))).not.toBeInTheDocument()
    expect(screen.queryByText(content => content.includes('805 m'))).not.toBeInTheDocument()
  })

  it('writes the overlap in the notation of the app language', async () => {
    await i18n.changeLanguage('de')
    render(<FusionQueuePage />, { wrapper: wrapper() })
    expect(await screen.findByText(/^98,4% .* 1 min/)).toBeInTheDocument()
  })

  it('formats fusion source dropdown distances with the active unit preference', async () => {
    render(<FusionPage />, { wrapper: wrapper('/fusion?group=group-1') })

    expect(
      await screen.findByText((content, element) => element?.tagName === 'OPTION' && content.includes('1.0 mi')),
    ).toBeInTheDocument()
    expect(
      screen.queryByText((content, element) => element?.tagName === 'OPTION' && content.includes('1.6 km')),
    ).not.toBeInTheDocument()
  })
})

describe('Comparing all recordings again', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.fetchRecordingGroups.mockResolvedValue([])
    mocks.getFusionQueue.mockResolvedValue({ items: [queueEntry], computing: false })
  })

  async function clickRescan() {
    render(
      <>
        <FusionQueuePage />
        <ToastContainer />
      </>,
      { wrapper: wrapper() },
    )
    await screen.findByText('Morning Ride')
    const button = screen.getByRole('button', { name: i18n.t('workshopOperations.fusionQueue.rescan') })
    expect(button).toBeEnabled()
    fireEvent.click(button)
    return button
  }

  it('cannot be started twice and shows the running comparison', async () => {
    let answer: (value: { computing: boolean }) => void = () => {}
    mocks.rescanFusionQueue.mockReturnValue(new Promise(resolve => (answer = resolve)))
    const button = await clickRescan()
    await waitFor(() => expect(button).toBeDisabled())
    expect(screen.queryByText(i18n.t('workshopOperations.fusionQueue.computing'))).not.toBeInTheDocument()

    mocks.getFusionQueue.mockResolvedValue({ items: [queueEntry], computing: true })
    answer({ computing: true })
    expect(await screen.findByText(i18n.t('workshopOperations.fusionQueue.computing'))).toBeInTheDocument()
    expect(button).toBeDisabled()
    expect(screen.getByText('Morning Ride')).toBeInTheDocument()
    expect(mocks.rescanFusionQueue).toHaveBeenCalledOnce()
  })

  it('reports a failed start and can be tried again', async () => {
    mocks.rescanFusionQueue.mockRejectedValue(new Error('failed'))
    const button = await clickRescan()
    expect(
      await screen.findByText(i18n.t('workshopOperations.fusionQueue.toasts.rescanFailedMessage')),
    ).toBeInTheDocument()
    await waitFor(() => expect(button).toBeEnabled())
  })
})

describe('Fusion into a recording group', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.fetchRecordingGroups.mockResolvedValue([])
    mocks.fetchRecordingGroup.mockResolvedValue(recordingGroup)
    mocks.fetchRecordingGroupMembers.mockResolvedValue(groupMembers)
    mocks.getFusionQueue.mockResolvedValue({ items: [], computing: false })
    mocks.fetchActivity.mockResolvedValue(null)
    mocks.fetchActivityStreams.mockResolvedValue([])
    mocks.executeFusionMerge.mockResolvedValue({ id: 'fused-1' })
  })

  it('reports the result as the group primary without asking', async () => {
    render(
      <>
        <FusionPage />
        <ToastContainer />
      </>,
      { wrapper: wrapper('/fusion?group=group-1') },
    )

    const fuse = await screen.findByRole('button', { name: i18n.t('workshopOperations.fusion.merge') })
    await waitFor(() => expect(fuse).toBeEnabled())
    fireEvent.click(fuse)

    expect(await screen.findByText(i18n.t('workshopOperations.fusion.toasts.primarySetMessage'))).toBeInTheDocument()
    expect(mocks.executeFusionMerge).toHaveBeenCalledWith(expect.objectContaining({ group_id: 'group-1' }))
    expect(screen.queryByRole('button', { name: i18n.t('common.no') })).not.toBeInTheDocument()
  })

  async function fuse() {
    render(
      <>
        <FusionPage />
        <ToastContainer />
      </>,
      { wrapper: wrapper('/fusion?group=group-1') },
    )
    const button = await screen.findByRole('button', { name: i18n.t('workshopOperations.fusion.merge') })
    await waitFor(() => expect(button).toBeEnabled())
    fireEvent.click(button)
  }

  it('words the warnings of the server itself and names each reason once', async () => {
    mocks.executeFusionMerge.mockResolvedValue({
      id: 'fused-1',
      warnings: ['Gear was unavailable', 'tag t-1 could not be linked', 'tag t-2 could not be linked'],
      warning_details: [
        { code: 'gear_unavailable', params: { gear_id: 'gear-1' }, message: 'Gear was unavailable' },
        { code: 'tags_incomplete', params: { tag_id: 't-1' }, message: 'tag t-1 could not be linked' },
        { code: 'tags_incomplete', params: { tag_id: 't-2' }, message: 'tag t-2 could not be linked' },
      ],
    })
    await fuse()

    expect(
      await screen.findByText(
        `${i18n.t('workshopOperations.fusion.warnings.gear_unavailable')} · ${i18n.t('workshopOperations.fusion.warnings.tags_incomplete')}`,
      ),
    ).toBeInTheDocument()
    expect(screen.queryByText(/could not be linked/)).not.toBeInTheDocument()
  })

  it.each([
    ['workshop_busy', 'workshop.problems.busy'],
    ['fusion_already_merged', 'workshopOperations.fusion.failures.fusion_already_merged'],
    ['something_new', 'workshopOperations.fusion.failures.other'],
  ])('explains the refusal %s without showing the raw answer', async (code, key) => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    mocks.executeFusionMerge.mockRejectedValue(new ApiError(409, 'raw server text', { code }))
    await fuse()

    expect(await screen.findByText(i18n.t(key))).toBeInTheDocument()
    expect(screen.queryByText(/raw server text/)).not.toBeInTheDocument()
  })
})
