import '@testing-library/jest-dom/vitest'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { dismissFusionCandidate, getFusionQueue, type FusionQueueEntry } from '@/api/importWizard'
import { addGroupMember, createRecordingGroup, fetchRecordingGroups } from '@/api/recordingGroups'
import { i18n } from '@/i18n/i18n'
import FusionQueuePage from './FusionQueuePage'

const addToast = vi.fn()
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/components/DuplicateReviewPanel', () => ({ default: () => <div data-testid="group-cards" /> }))
vi.mock('@/components/fusion/FusionGroupContextDialog', () => ({ default: () => <div data-testid="group-dialog" /> }))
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
  const queryClient = renderPage()
  await screen.findByText('Morning Ride')
  return queryClient
}

function renderPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={['/workshop/fusion']}>
        <Routes>
          <Route path="/workshop/fusion" element={<FusionQueuePage />} />
          <Route path="/fusion" element={<FusionFormProbe />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return queryClient
}

const FusionFormProbe = () => <div data-testid="fusion-form">{useLocation().search}</div>

const queueText = (key: string) => i18n.t(`workshopOperations.fusionQueue.${key}`)
const queueButton = (key: string) => screen.getByRole('button', { name: queueText(key) })
const groupOnly = () => queueText('groupOnly')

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
    const buttons = ['groupOnly', 'merge', 'dismiss'].map(queueButton)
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
    fireEvent.click(screen.getByRole('button', { name: groupOnly() }))

    await waitFor(() => expect(addGroupMember).toHaveBeenCalledWith('group-1', 'activity-a'))
    expect(createRecordingGroup).not.toHaveBeenCalled()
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

describe('FusionQueuePage answers', () => {
  beforeEach(() => vi.clearAllMocks())

  const filled = (button: HTMLElement) => /(^|\s)bg-accent-DEFAULT(\s|$)/.test(button.className)

  it.each<[string, Groups, string[]]>([
    ['neither is in a group', { group_id_a: null, group_id_b: null }, ['groupOnly', 'dismiss', 'merge']],
    ['one is in a group', { group_id_a: 'group-1', group_id_b: null }, ['groupOnly', 'dismiss', 'merge']],
    ['they are in different groups', { group_id_a: 'group-1', group_id_b: 'group-2' }, ['dismiss', 'merge']],
    ['they are in the same group', { group_id_a: 'group-1', group_id_b: 'group-1' }, []],
  ])('offers what fits when %s', async (_name, groups, answers) => {
    await renderQueue(groups)
    const [, ...buttons] = screen.getAllByRole('button') // the first one compares all recordings again
    expect(buttons.map(button => button.textContent)).toEqual(answers.map(queueText))
    expect(buttons.filter(filled).map(button => button.textContent)).toEqual(
      answers.includes('groupOnly') ? [groupOnly()] : [],
    )
  })

  it('opens the fusion form for two recordings without a group', async () => {
    await renderQueue({ group_id_a: null, group_id_b: null })
    fireEvent.click(queueButton('merge'))
    expect(await screen.findByTestId('fusion-form')).toHaveTextContent('?ids=activity-a,activity-b')
  })

  it.each([null, 'group-2'])('asks first when a recording is in a group (other group: %s)', async other => {
    await renderQueue({ group_id_a: 'group-1', group_id_b: other })
    fireEvent.click(queueButton('merge'))
    expect(screen.getByTestId('group-dialog')).toBeInTheDocument()
  })

  it('drops a pair that stays separate and renews the badge of the activity list', async () => {
    vi.mocked(dismissFusionCandidate).mockResolvedValue(undefined)
    const queryClient = await renderQueue({ group_id_a: null, group_id_b: null })
    queryClient.setQueryData(['recording-groups-badge'], 1)
    fireEvent.click(queueButton('dismiss'))
    await waitFor(() => expect(screen.queryByText('Morning Ride')).not.toBeInTheDocument())
    expect(dismissFusionCandidate).toHaveBeenCalledWith('activity-a', 'activity-b')
    expect(queryClient.getQueryState(['recording-groups-badge'])?.isInvalidated).toBe(true)
  })

  it('keeps the pair when the answer could not be saved', async () => {
    vi.mocked(dismissFusionCandidate).mockRejectedValue(new Error('offline'))
    await renderQueue({ group_id_a: null, group_id_b: null })
    fireEvent.click(queueButton('dismiss'))
    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'error', title: queueText('toasts.dismissFailedTitle') }),
      ),
    )
    expect(screen.getByText('Morning Ride')).toBeInTheDocument()
  })
})

describe('FusionQueuePage sections', () => {
  beforeEach(() => vi.clearAllMocks())

  const shown = () =>
    ['noGpsPairs', 'loadFailed', 'computing', 'openPairsHint'].filter(key => screen.queryByText(queueText(key)))
  const answer = (response: Promise<unknown>) =>
    vi
      .mocked(getFusionQueue)
      .mockReset()
      .mockReturnValue(response as never)

  it('puts the open pairs before the groups', async () => {
    await renderQueue({ group_id_a: null, group_id_b: null })
    expect(screen.getAllByRole('heading', { level: 2 }).map(heading => heading.textContent)).toEqual([
      `${queueText('gpsSimilarityPairs')} 1`,
      i18n.t('workshopOperations.duplicateReview.groupedTitle'),
    ])
    expect(getFusionQueue).toHaveBeenCalledWith(100)
  })

  it('shows that the pairs are loading', () => {
    answer(new Promise(() => {}))
    renderPage()
    expect(screen.getByRole('region', { name: queueText('gpsSimilarityPairs') })).toHaveTextContent(
      i18n.t('common.loading'),
    )
    expect(shown()).toEqual([])
  })

  it.each<[string, () => Promise<unknown>, string[]]>([
    ['the request failed', () => Promise.reject(new Error('offline')), ['loadFailed']],
    ['a comparison runs without a pair yet', async () => ({ items: [], computing: true }), ['computing']],
    [
      'a comparison runs and there are pairs',
      async () => ({ items: [queueEntry], computing: true }),
      ['computing', 'openPairsHint'],
    ],
    ['there is nothing to decide', async () => queueOf(), ['noGpsPairs']],
  ])('tells when %s', async (_name, response, texts) => {
    answer(response())
    renderPage()
    await waitFor(() => expect(shown()).toEqual(texts))
  })

  it('shows that the pairs are loading while the browser is offline', () => {
    onlineManager.setOnline(false)
    try {
      answer(Promise.resolve(queueOf()))
      renderPage()
      expect(getFusionQueue).not.toHaveBeenCalled()
      expect(screen.getByRole('region', { name: queueText('gpsSimilarityPairs') })).toHaveTextContent(
        i18n.t('common.loading'),
      )
    } finally {
      onlineManager.setOnline(true)
    }
  })

  it('keeps the pairs when a refresh fails', async () => {
    const queryClient = await renderQueue({ group_id_a: null, group_id_b: null })
    vi.mocked(getFusionQueue).mockReset().mockRejectedValue(new Error('offline'))
    void queryClient.invalidateQueries({ queryKey: ['fusion-queue'] })
    expect(await screen.findByText(queueText('loadFailed'))).toBeInTheDocument()
    expect(screen.getByText('Morning Ride')).toBeInTheDocument()
    expect(queueButton('groupOnly')).toBeEnabled()
  })

  it('does not claim that there are no groups when they could not be loaded', async () => {
    vi.mocked(fetchRecordingGroups).mockRejectedValueOnce(new Error('offline'))
    answer(Promise.resolve(queueOf()))
    const queryClient = renderPage()
    const groups = screen.getByRole('region', { name: i18n.t('workshopOperations.duplicateReview.groupedTitle') })
    expect(await within(groups).findByRole('alert')).toHaveTextContent(queueText('loadFailed'))
    expect(within(groups).queryByTestId('group-cards')).not.toBeInTheDocument()

    void queryClient.invalidateQueries({ queryKey: ['recording-groups'] })
    expect(await within(groups).findByTestId('group-cards')).toBeInTheDocument()
    expect(within(groups).queryByRole('alert')).not.toBeInTheDocument()
  })

  it.each([
    ['no groups', [], false],
    ['groups', [{ id: 'group-1', members: [] }], true],
  ])('shows the error line when a refresh fails after %s were loaded', async (_name, loaded, keepsCards) => {
    vi.mocked(fetchRecordingGroups)
      .mockResolvedValueOnce(loaded as never)
      .mockRejectedValueOnce(new Error('offline'))
    answer(Promise.resolve(queueOf()))
    const queryClient = renderPage()
    expect(await screen.findByTestId('group-cards')).toBeInTheDocument()

    void queryClient.invalidateQueries({ queryKey: ['recording-groups'] })
    expect(await screen.findByRole('alert')).toHaveTextContent(queueText('loadFailed'))
    expect(screen.queryAllByTestId('group-cards')).toHaveLength(keepsCards ? 1 : 0)
  })

  it('caps the number of open pairs', async () => {
    answer(
      Promise.resolve(
        queueOf(...Array.from({ length: 100 }, (_, i) => ({ ...queueEntry, activity_id_b: `activity-${i}` }))),
      ),
    )
    renderPage()
    expect(await screen.findByRole('heading', { name: `${queueText('gpsSimilarityPairs')} 99+` })).toBeInTheDocument()
  })
})
