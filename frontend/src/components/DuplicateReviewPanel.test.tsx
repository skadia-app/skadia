import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import type { ReactNode } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { revertFusion } from '@/api/fusion'
import { dissolveRecordingGroup, releaseRecordings } from '@/api/recordingGroups'
import type { GroupOverview } from '@/api/recordingGroups'
import { group, recording } from '@/pages/fusionQueue.test-support'
import { fmtDateTime } from '@/lib/format'
import { i18n } from '@/i18n/i18n'
import DuplicateReviewPanel from './DuplicateReviewPanel'

const addToast = vi.fn()
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast }) }))
vi.mock('@/api/fusion', () => ({ revertFusion: vi.fn() }))
vi.mock('@/api/recordingGroups', () => ({ dissolveRecordingGroup: vi.fn(), releaseRecordings: vi.fn() }))
const member = (id: string, isFused = false) => recording(id, { is_fused: isFused })

const text = (key: string) => i18n.t(`workshopOperations.${key}`)
const button = (key: string) => screen.getByRole('button', { name: text(key) })

const renderPanel = (...groups: GroupOverview[]) => renderWithClient(<DuplicateReviewPanel groups={groups} />)

function renderWithClient(ui: ReactNode) {
  const queryClient = new QueryClient()
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  )
  return queryClient
}

function cacheRecordingDetails(queryClient: QueryClient) {
  for (const id of ['a', 'b', 'unrelated']) queryClient.setQueryData(['activity', id], { id })
}

function expectMemberDetailsInvalidated(queryClient: QueryClient) {
  for (const id of ['a', 'b']) expect(queryClient.getQueryState(['activity', id])?.isInvalidated).toBe(true)
  expect(queryClient.getQueryState(['activity', 'unrelated'])?.isInvalidated).toBe(false)
}

beforeEach(() => {
  vi.clearAllMocks()
})

describe('cards of the recording groups', () => {
  it('lets a group open the editor without choosing a sport', () => {
    renderPanel(group('g1', member('a'), { ...member('b'), sport_type: 'hiking' }), group('g2', member('c')))
    const buttons = screen.getAllByRole('button')
    expect(buttons.filter(b => /(^|\s)bg-accent-DEFAULT(\s|$)/.test(b.className))).toEqual([])
    for (const merge of screen.getAllByRole('button', { name: text('fusionQueue.merge') })) {
      expect(merge).toBeEnabled()
    }
  })

  it('offers fusing only with two recordings that are not yet part of a fusion', () => {
    renderPanel(group('g1', member('a'), { ...member('b'), fusion_source_count: 1 }, member('result', true)))
    expect(button('fusionQueue.merge')).toBeEnabled()
    expect(screen.queryByText(text('fusion.tooFewSources'))).not.toBeInTheDocument()

    renderPanel(group('g2', { ...member('c'), fusion_source_count: 1 }, member('d', true)))
    expect(screen.getAllByRole('button', { name: text('fusionQueue.merge') })).toHaveLength(1)
    expect(screen.getByText(text('fusion.tooFewSources'))).toBeInTheDocument()
  })

  it('names the number of recordings once, next to the time difference', () => {
    renderPanel(group('g1', member('a'), { ...member('b'), started_at: '2026-05-31T08:05:00Z' }))
    const count = i18n.t('workshopOperations.duplicateReview.recordingCount', { count: 2 })
    expect(screen.getAllByText(count, { exact: false })).toHaveLength(1)
    expect(
      screen.getByText(i18n.t('recordingCards.difference', { time: '5 min' }), { exact: false }),
    ).toBeInTheDocument()
  })

  it('says that there are no groups yet', () => {
    renderPanel()
    expect(screen.getByText(text('duplicateReview.empty'))).toBeInTheDocument()
  })
})

describe('dissolving a group in the overview', () => {
  it('confirms exactly the recordings shown before a refresh and reloads a stale group', async () => {
    const mixed = group('g1', member('a'), member('b'), member('c'), member('d'))
    mixed.separation = { action: 'release', connected_ids: ['a', 'b'], release_ids: ['c', 'd'], revert_results: [] }
    const load = vi
      .fn()
      .mockResolvedValueOnce([mixed])
      .mockResolvedValue([group('g1', member('a'), member('b'))])
    const Overview = () => {
      const { data } = useQuery<GroupOverview[]>({ queryKey: ['recording-groups'], queryFn: load })
      return data && <DuplicateReviewPanel groups={data} />
    }
    vi.mocked(releaseRecordings).mockRejectedValueOnce(new ApiError(409, '', { code: 'groups_changed', status: 409 }))
    const client = renderWithClient(<Overview />)
    fireEvent.click(await screen.findByRole('button', { name: text('recordingGroup.release') }))
    expect(screen.getByRole('article')).not.toContainElement(screen.getByRole('dialog'))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByRole('list', { name: text('recordingGroup.release') })).toHaveFocus()
    expect(dialog.getByText(text('recordingGroup.releaseEffect'))).toBeVisible()
    expect(dialog.getAllByRole('listitem')).toHaveLength(2)
    expect(dialog.getByText('Recording c')).toBeInTheDocument()
    expect(dialog.getByText('Recording d')).toBeInTheDocument()
    expect(dialog.queryByText('Recording a')).not.toBeInTheDocument()
    await act(() => client.invalidateQueries({ queryKey: ['recording-groups'] }))
    await screen.findByRole('button', { name: text('recordingGroup.dissolveGroup') })
    fireEvent.click(button('recordingGroup.confirmRelease'))
    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ title: i18n.t('recordingCards.changed') })),
    )
    expect(releaseRecordings).toHaveBeenCalledExactlyOnceWith('g1', ['a', 'b', 'c', 'd'], ['c', 'd'])
    expect(dissolveRecordingGroup).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(load).toHaveBeenCalledTimes(3)
  })

  it('offers the outer results from the server, including one outside the group', async () => {
    const connected = group('g1', member('a'), member('b'), member('c'), member('d'))
    const started_at = connected.recordings[0].started_at
    connected.separation = {
      action: 'revert',
      connected_ids: ['a', 'b', 'c', 'd'],
      release_ids: [],
      revert_results: [
        { id: 'b', display_title: 'First result', started_at },
        { id: 'outside', display_title: 'Outer result', started_at },
      ],
    }
    const client = renderPanel(connected)
    client.setQueryData(['activity', 'outside'], {})
    client.setQueryData(['activity', 'outside-source'], {})
    expect(screen.queryByRole('button', { name: text('recordingGroup.dissolveGroup') })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /First result/ })).toBeEnabled()
    fireEvent.click(screen.getByRole('button', { name: /Outer result/ }))
    expect(screen.getByRole('dialog')).toHaveTextContent(
      i18n.t('activityActions.revertFusionWarning', { title: 'Outer result' }),
    )
    expect(revertFusion).not.toHaveBeenCalled()
    fireEvent.click(
      within(screen.getByRole('dialog')).getByRole('button', { name: i18n.t('activityActions.revertFusion') }),
    )
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(revertFusion).toHaveBeenCalledExactlyOnceWith('outside')
    expect(client.getQueryState(['activity', 'outside'])?.isInvalidated).toBe(true)
    expect(client.getQueryState(['activity', 'outside-source'])?.isInvalidated).toBe(true)
    expect(dissolveRecordingGroup).not.toHaveBeenCalled()
  })

  it.each(['release', 'revert', 'blocked'] as const)('closes a stale undo question on refresh to %s', async action => {
    const original = group('g1', member('a'), member('b'))
    const started_at = original.recordings[0].started_at
    const result = { id: 'b', display_title: 'Original result', started_at }
    original.separation = { action: 'revert', connected_ids: ['a', 'b'], release_ids: [], revert_results: [result] }
    const next = {
      ...original,
      separation: {
        action,
        connected_ids: [],
        release_ids: [],
        revert_results: action === 'blocked' ? [] : [{ ...result, id: action === 'release' ? 'b' : 'c' }],
      },
    }
    const load = vi.fn().mockResolvedValueOnce([original]).mockResolvedValue([next])
    const Overview = () => {
      const { data } = useQuery<GroupOverview[]>({ queryKey: ['recording-groups'], queryFn: load })
      return data && <DuplicateReviewPanel groups={data} />
    }
    const client = renderWithClient(<Overview />)
    fireEvent.click(await screen.findByRole('button', { name: /Original result/ }))
    expect(screen.getByRole('dialog')).toBeVisible()
    await act(() => client.invalidateQueries({ queryKey: ['recording-groups'] }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ title: i18n.t('recordingCards.changed') }))
    expect(revertFusion).not.toHaveBeenCalled()
    if (action === 'blocked') {
      expect(screen.getByText(text('recordingGroup.separationBlocked'))).toBeVisible()
      expect(screen.queryByRole('button', { name: text('recordingGroup.dissolveGroup') })).toBeNull()
    }
  })

  it('distinguishes identical titles and treats a plain undo conflict as stale', async () => {
    const connected = group('g1', member('a'), member('b'))
    const result = { display_title: 'Same title', started_at: connected.recordings[0].started_at }
    connected.separation = {
      action: 'revert',
      connected_ids: ['a', 'b'],
      release_ids: [],
      revert_results: [
        { ...result, id: 'a', distance_m: 250 },
        { ...result, id: 'b', distance_m: 400 },
        { ...result, id: 'c', distance_m: 400 },
      ],
    }
    vi.mocked(revertFusion).mockRejectedValueOnce(new ApiError(409, '', { status: 409 }))
    const client = renderPanel(connected)
    client.setQueryData(['recording-groups'], [connected])
    expect(screen.getByRole('button', { name: /250 m/ })).toHaveTextContent(fmtDateTime(result.started_at))
    const label = 'Same title · ' + fmtDateTime(result.started_at) + ' · 400 m · #2'
    fireEvent.click(screen.getByRole('button', { name: /400 m · #2/ }))
    const dialog = screen.getByRole('dialog')
    expect(dialog).toHaveTextContent(label)
    fireEvent.click(within(dialog).getByRole('button', { name: i18n.t('activityActions.revertFusion') }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(revertFusion).toHaveBeenCalledExactlyOnceWith('b')
    expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ title: i18n.t('recordingCards.changed') }))
    expect(client.getQueryState(['recording-groups'])?.isInvalidated).toBe(true)
  })

  it.each(['de', 'en', 'fr', 'it', 'es'])('distinguishes cancel and undo in %s', async language => {
    await i18n.changeLanguage(language)
    const connected = group('g1', member('a'), member('b'))
    connected.separation = {
      action: 'revert',
      connected_ids: ['a', 'b'],
      release_ids: [],
      revert_results: [{ id: 'a', display_title: 'Result', started_at: connected.recordings[0].started_at }],
    }
    renderPanel(connected)
    fireEvent.click(screen.getByRole('button', { name: /Result/ }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByRole('button', { name: i18n.t('activityActions.revertFusion') })).not.toBe(
      dialog.getByRole('button', { name: i18n.t('common.cancel') }),
    )
  })

  it.each([0, 1])('qualifies the counting explanation for %i external sources', count => {
    const free = group('g1', member('a'), recording('b', { fusion_source_count: count }))
    free.separation = { action: 'dissolve', connected_ids: [], release_ids: ['a', 'b'], revert_results: [] }
    renderPanel(free)
    fireEvent.click(button('recordingGroup.dissolveGroup'))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByText(text('recordingGroup.dissolveWithoutFusion'))).toBeVisible()
    expect(dialog.queryAllByText(text('recordingGroup.externalSource'))).toHaveLength(count)
  })

  it('asks first, then removes the card without a success message', async () => {
    vi.mocked(dissolveRecordingGroup).mockResolvedValue(undefined)
    const client = renderPanel(group('g1', member('a'), member('b')))
    cacheRecordingDetails(client)
    client.setQueryData(['recording-groups'], [])
    client.setQueryData(['recording-groups-badge'], 1)
    fireEvent.click(button('recordingGroup.dissolveGroup'))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText(text('recordingGroup.dissolveQuestion'))).toBeInTheDocument()
    expect(within(dialog).getByText(text('recordingGroup.dissolveWithoutFusion'))).toBeInTheDocument()
    expect(dissolveRecordingGroup).not.toHaveBeenCalled()

    fireEvent.click(button('recordingGroup.confirmDissolveYes'))
    await waitFor(() => expect(screen.queryAllByText('Recording a')).toHaveLength(0))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(dissolveRecordingGroup).toHaveBeenCalledExactlyOnceWith('g1')
    expect(addToast).not.toHaveBeenCalled()
    expect(client.getQueryState(['recording-groups'])?.isInvalidated).toBe(true)
    expect(client.getQueryState(['recording-groups-badge'])?.isInvalidated).toBe(true)
    expectMemberDetailsInvalidated(client)
  })

  it('says what happens to the result of a fusion', () => {
    renderPanel(group('g1', member('a', true), member('b')))
    fireEvent.click(button('recordingGroup.dissolveGroup'))
    expect(screen.getByText(text('recordingGroup.dissolveWithFusion'))).toBeInTheDocument()
    expect(screen.queryByText(text('recordingGroup.dissolveWithoutFusion'))).not.toBeInTheDocument()
  })

  it('keeps the group when cancelled', () => {
    renderPanel(group('g1', member('a'), member('b')))
    fireEvent.click(button('recordingGroup.dissolveGroup'))
    fireEvent.click(screen.getByRole('button', { name: i18n.t('common.cancel') }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getAllByText('Recording a')[0]).toBeInTheDocument()
    expect(dissolveRecordingGroup).not.toHaveBeenCalled()
  })

  it('stays open while the group is being dissolved', async () => {
    let finish = () => {}
    vi.mocked(dissolveRecordingGroup).mockReturnValue(new Promise(resolve => (finish = resolve)))
    renderPanel(group('g1', member('a'), member('b')))
    const pressEscape = () =>
      fireEvent.keyDown(screen.getByText(text('recordingGroup.dissolveQuestion')), { key: 'Escape' })
    fireEvent.click(button('recordingGroup.dissolveGroup'))
    pressEscape()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    fireEvent.click(button('recordingGroup.dissolveGroup'))
    fireEvent.click(button('recordingGroup.confirmDissolveYes'))
    await waitFor(() => expect(button('recordingGroup.confirmDissolveYes')).toBeDisabled())
    expect(screen.getByRole('button', { name: i18n.t('common.cancel') })).toBeDisabled()
    pressEscape()
    expect(screen.getByRole('dialog')).toBeInTheDocument()

    finish()
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('explains a failure and leaves the question open', async () => {
    vi.mocked(dissolveRecordingGroup).mockRejectedValue(new ApiError(409, '', { status: 409, code: 'fusion_busy' }))
    renderPanel(group('g1', member('a'), member('b')))
    fireEvent.click(button('recordingGroup.dissolveGroup'))
    fireEvent.click(button('recordingGroup.confirmDissolveYes'))
    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith({
        type: 'error',
        title: i18n.t('fusionGroupContext.toasts.fusionInProgressTitle'),
        message: i18n.t('fusionGroupContext.toasts.fusionInProgressMessage'),
        duration: 0,
      }),
    )
    expect(button('recordingGroup.confirmDissolveYes')).toBeEnabled()
    expect(screen.getAllByText('Recording a')[0]).toBeInTheDocument()
  })

  it('drops the card when the refresh shows that the group is gone already', async () => {
    vi.mocked(dissolveRecordingGroup).mockRejectedValue(new ApiError(404, '', { status: 404 }))
    const load = vi
      .fn()
      .mockResolvedValueOnce([group('g1', member('a'), member('b'))])
      .mockResolvedValue([])
    const Overview = () => {
      const { data } = useQuery<GroupOverview[]>({ queryKey: ['recording-groups'], queryFn: load })
      return data && <DuplicateReviewPanel groups={data} />
    }
    const client = renderWithClient(<Overview />)
    cacheRecordingDetails(client)
    client.setQueryData(['recording-group', 'g1'], {})
    await screen.findAllByText('Recording a')
    fireEvent.click(button('recordingGroup.dissolveGroup'))
    fireEvent.click(button('recordingGroup.confirmDissolveYes'))
    await waitFor(() => expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    await waitFor(() => expect(screen.queryAllByText('Recording a')).toHaveLength(0))
    expect(load).toHaveBeenCalledTimes(2)
    expect(client.getQueryState(['recording-group', 'g1'])?.isInvalidated).toBe(true)
    expectMemberDetailsInvalidated(client)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})
