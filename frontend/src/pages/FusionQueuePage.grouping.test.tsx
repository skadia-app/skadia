import '@testing-library/jest-dom/vitest'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, apiClient } from '@/api/client'
import { dismissFusionCandidate, getFusionQueue, type FusionQueueEntry } from '@/api/importWizard'
import { addGroupMember, createRecordingGroup, fetchRecordingGroup, fetchRecordingGroups } from '@/api/recordingGroups'
import { i18n } from '@/i18n/i18n'
import { queueEntry } from './fusionQueue.test-support'
import FusionQueuePage from './FusionQueuePage'

const addToast = vi.fn()
const clearGroup = vi.fn()
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast, clearGroup }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/components/DuplicateReviewPanel', () => ({ default: () => <div data-testid="group-cards" /> }))
vi.mock('@/components/fusion/FusionGroupContextDialog', () => ({ default: () => <div data-testid="group-dialog" /> }))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(),
}))
vi.mock('@/api/recordingGroups', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/recordingGroups')>()),
  fetchRecordingGroup: vi.fn(),
  fetchRecordingGroups: vi.fn(async () => []),
  createRecordingGroup: vi.fn(async () => ({ id: 'new-group' })),
  addGroupMember: vi.fn(async () => undefined),
}))
vi.mock('@/api/importWizard', () => ({
  getFusionQueue: vi.fn(),
  dismissFusionCandidate: vi.fn(),
  restoreFusionCandidate: vi.fn(),
  rescanFusionQueue: vi.fn(),
}))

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
          <Route path="/activities/group/:id" element={<GroupProbe />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return queryClient
}

const GroupProbe = () => <div data-testid="group-page">{useLocation().pathname}</div>
const FusionFormProbe = () => <div data-testid="fusion-form">{useLocation().search}</div>

const queueText = (key: string) => i18n.t(`workshopOperations.fusionQueue.${key}`)
const queueButton = (key: string) => screen.getByRole('button', { name: queueText(key) })
const groupOnly = () => queueText('groupOnly')
/** The buttons of the open pairs, without those of the whole page. */
const pairButtons = () =>
  within(screen.getByRole('region', { name: new RegExp(queueText('gpsSimilarityPairs')) })).queryAllByRole('button')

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
    expect(pairButtons()).toEqual([])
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

describe('FusionQueuePage merging recording groups', () => {
  const groups = { group_id_a: 'one', group_id_b: 'two' }
  const recordings = (id: string, ...names: string[]) =>
    ({
      id,
      primary_activity_id: names[0],
      members: names.map(name => ({
        activity_id: name,
        title: name,
        sport_type: 'cycling',
        started_at: '2026-03-22T09:00:00Z',
        distance_m: 12000,
        elevation_gain_m: null,
      })),
    }) as never
  const confirm = () => within(screen.getByRole('dialog')).getByRole('button', { name: queueText('mergeGroups') })
  async function open() {
    const client = await renderQueue(groups, Promise.resolve(queueOf({ ...queueEntry, ...groups })))
    fireEvent.click(queueButton('mergeGroups'))
    await screen.findByText('Watch')
    return client
  }
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(fetchRecordingGroup)
      .mockReset()
      .mockResolvedValueOnce(recordings('one', 'Bike', 'Phone'))
      .mockResolvedValueOnce(recordings('two', 'Watch', 'Computer'))
    vi.mocked(apiClient).mockReset()
  })

  it('replaces both snapshots on conflict and waits for a new confirmation, then refreshes every detail', async () => {
    vi.mocked(fetchRecordingGroup)
      .mockResolvedValueOnce(recordings('one', 'Bike', 'Phone', 'Extra'))
      .mockResolvedValueOnce(recordings('two', 'Watch', 'Computer'))
    vi.mocked(apiClient)
      .mockRejectedValueOnce(new ApiError(409, '', { status: 409, code: 'groups_changed' }))
      .mockResolvedValueOnce({ id: 'one', primary_activity_id: 'Computer' })
    const client = await open()
    expect(fetchRecordingGroup).toHaveBeenCalledWith('one')
    expect(fetchRecordingGroup).toHaveBeenCalledWith('two')
    fireEvent.click(confirm())
    expect(await screen.findByText('Extra')).toBeInTheDocument()
    expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('groupMerge.changed'))
    expect(apiClient).toHaveBeenCalledTimes(1)
    expect(apiClient).toHaveBeenCalledWith('/recording-groups/one/merge', {
      method: 'POST',
      body: { group_id: 'two', activity_ids: ['Bike', 'Phone', 'Watch', 'Computer'] },
    })
    const ids = ['Bike', 'Phone', 'Extra', 'Watch', 'Computer']
    for (const id of ids) client.setQueryData(['activity', id], { id })
    fireEvent.click(confirm())
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(apiClient).toHaveBeenLastCalledWith('/recording-groups/one/merge', {
      method: 'POST',
      body: { group_id: 'two', activity_ids: ids },
    })
    for (const id of ids) expect(client.getQueryState(['activity', id])?.isInvalidated).toBe(true)
    expect(addToast).toHaveBeenCalledWith(
      expect.objectContaining({
        type: 'success',
        message: expect.stringContaining('Computer'),
        action: expect.objectContaining({ onClick: expect.any(Function) }),
      }),
    )
  })

  it('restores focus after the pair disappears and links to the surviving group', async () => {
    vi.mocked(apiClient).mockResolvedValueOnce({ id: 'one', primary_activity_id: 'Computer' })
    await renderQueue(groups)
    const trigger = queueButton('mergeGroups')
    trigger.focus()
    fireEvent.click(trigger)
    await screen.findByText('Watch')
    fireEvent.click(confirm())
    const heading = screen.getByRole('heading', { name: new RegExp(queueText('gpsSimilarityPairs')) })
    await waitFor(() => expect(heading).toHaveFocus())
    expect(trigger).not.toBeInTheDocument()
    expect(addToast).toHaveBeenCalledWith(
      expect.objectContaining({ type: 'success', duration: 0, group: expect.any(String) }),
    )
    expect(clearGroup).toHaveBeenCalledWith(addToast.mock.calls[0][0].group)
    expect(clearGroup.mock.invocationCallOrder[0]).toBeLessThan(addToast.mock.invocationCallOrder[0])
    act(() => addToast.mock.calls[0][0].action.onClick())
    expect(await screen.findByTestId('group-page')).toHaveTextContent('/activities/group/one')
  })

  it('keeps focus on the queue through a slow reload after the initial read returns 404', async () => {
    vi.mocked(fetchRecordingGroup)
      .mockReset()
      .mockResolvedValueOnce(recordings('one', 'Bike'))
      .mockRejectedValueOnce(new ApiError(404, '', { status: 404 }))
    let reload = (_queue: never) => {}
    await renderQueue(
      groups,
      new Promise(resolve => {
        reload = resolve
      }),
    )
    const trigger = queueButton('mergeGroups')
    trigger.focus()
    fireEvent.click(trigger)
    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith({ type: 'error', title: i18n.t('groupMerge.gone'), duration: 0 }),
    )
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(getFusionQueue).toHaveBeenCalledTimes(2)
    const heading = screen.getByRole('heading', { name: new RegExp(queueText('gpsSimilarityPairs')) })
    await waitFor(() => expect(heading).toHaveFocus())
    expect(trigger).toBeInTheDocument()
    reload(queueOf())
    await waitFor(() => expect(trigger).not.toBeInTheDocument())
    expect(heading).toHaveFocus()
    expect(apiClient).not.toHaveBeenCalled()
  })

  it('does not confirm a detail response missing its primary recording', async () => {
    vi.mocked(fetchRecordingGroup)
      .mockReset()
      .mockResolvedValueOnce(recordings('one', 'Bike'))
      .mockResolvedValueOnce({
        id: 'two',
        primary_activity_id: 'missing',
        members: [{ activity_id: 'Watch' }],
      } as never)
    await renderQueue(groups)
    fireEvent.click(queueButton('mergeGroups'))
    expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('groupMerge.loadFailed'))
    expect(confirm()).toBeDisabled()
    expect(apiClient).not.toHaveBeenCalled()
  })

  it('waits for a manual retry if either group fails to load and keeps the confirmed list stable', async () => {
    vi.mocked(fetchRecordingGroup)
      .mockReset()
      .mockResolvedValueOnce(recordings('one', 'Bike'))
      .mockRejectedValueOnce(new Error('offline'))
      .mockResolvedValueOnce(recordings('one', 'Bike'))
      .mockResolvedValueOnce(recordings('two', 'Watch'))
    const client = await renderQueue(groups, Promise.resolve(queueOf({ ...queueEntry, ...groups })))
    fireEvent.click(queueButton('mergeGroups'))
    const retry = await screen.findByRole('button', { name: i18n.t('common.retry') })
    await waitFor(() => expect(getFusionQueue).toHaveBeenCalledTimes(2))
    expect(fetchRecordingGroup).toHaveBeenCalledTimes(2)
    expect(confirm()).toBeDisabled()
    fireEvent.click(retry)
    await screen.findByText('Watch')
    await client.invalidateQueries({ queryKey: ['recording-group'] })
    expect(fetchRecordingGroup).toHaveBeenCalledTimes(4)
    expect(confirm()).toBeEnabled()
  })

  it('cannot confirm a partial load or an outdated snapshot after a failed reload', async () => {
    vi.mocked(fetchRecordingGroup)
      .mockRejectedValueOnce(new Error('offline'))
      .mockResolvedValueOnce(recordings('two', 'Watch'))
      .mockResolvedValueOnce(recordings('one', 'Bike', 'Extra'))
      .mockResolvedValueOnce(recordings('two', 'Watch'))
    vi.mocked(apiClient).mockRejectedValueOnce(new ApiError(409, '', { status: 409, code: 'groups_changed' }))
    await open()
    fireEvent.click(confirm())
    const retry = await screen.findByRole('button', { name: i18n.t('common.retry') })
    expect(confirm()).toBeDisabled()
    expect(screen.queryByText('Bike')).not.toBeInTheDocument()
    fireEvent.click(retry)
    await screen.findByText('Extra')
    expect(confirm()).toBeEnabled()
    expect(apiClient).toHaveBeenCalledTimes(1)
  })

  it('links to both groups when the chosen recording would be hidden', async () => {
    vi.mocked(apiClient).mockRejectedValueOnce(new ApiError(409, '', { status: 409, code: 'primary_hidden' }))
    await open()
    fireEvent.click(confirm())
    const notice = await screen.findByRole('alert')
    expect(
      within(notice)
        .getAllByRole('link')
        .map(a => a.getAttribute('href')),
    ).toEqual(['/activities/group/one', '/activities/group/two'])
    expect(confirm()).toBeDisabled()
    expect(getFusionQueue).toHaveBeenCalledTimes(2)
  })

  it.each([
    [404, undefined, 'groupMerge.gone'],
    [409, 'fusion_busy', 'groupMerge.busy'],
    [409, 'multisport_leg', 'fusionGroupContext.toasts.multisportLegTitle'],
  ] as const)('leaves a persistent error and reloads the queue on %i %s', async (status, code, key) => {
    vi.mocked(apiClient).mockRejectedValueOnce(new ApiError(status, '', { status, code }))
    await open()
    fireEvent.click(confirm())
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(getFusionQueue).toHaveBeenCalledTimes(2)
    expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error', title: i18n.t(key), duration: 0 }))
    for (const button of pairButtons()) expect(button).toBeEnabled()
  })
})

describe('FusionQueuePage answers', () => {
  beforeEach(() => vi.clearAllMocks())

  const filled = (button: HTMLElement) => /(^|\s)bg-accent-DEFAULT(\s|$)/.test(button.className)

  it.each<[string, Groups, string[]]>([
    ['neither is in a group', { group_id_a: null, group_id_b: null }, ['groupOnly', 'dismiss', 'merge']],
    ['one is in a group', { group_id_a: 'group-1', group_id_b: null }, ['groupOnly', 'dismiss', 'merge']],
    [
      'they are in different groups',
      { group_id_a: 'group-1', group_id_b: 'group-2' },
      ['mergeGroups', 'dismiss', 'merge'],
    ],
    ['they are in the same group', { group_id_a: 'group-1', group_id_b: 'group-1' }, []],
  ])('offers what fits when %s', async (_name, groups, answers) => {
    await renderQueue(groups)
    const buttons = pairButtons()
    expect(buttons.map(button => button.textContent)).toEqual(answers.map(queueText))
    expect(buttons.filter(filled).map(button => button.textContent)).toEqual(
      answers.filter(answer => ['groupOnly', 'mergeGroups'].includes(answer)).map(queueText),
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
