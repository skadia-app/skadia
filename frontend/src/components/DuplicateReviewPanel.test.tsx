import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import type { ReactNode } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { dissolveRecordingGroup } from '@/api/recordingGroups'
import type { RecordingGroup, RecordingGroupMember } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import DuplicateReviewPanel from './DuplicateReviewPanel'

const addToast = vi.fn()
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast }) }))
vi.mock('@/api/recordingGroups', () => ({ dissolveRecordingGroup: vi.fn() }))
vi.mock('@/api/activities', () => ({ fetchActivityStreams: vi.fn(async () => []) }))
vi.mock('@/components/fusion/QueueMiniMap', () => ({ default: () => null }))

function member(id: string, isFused = false): RecordingGroupMember {
  return {
    activity_id: id,
    is_fused: isFused,
    fusion_source_count: isFused ? 2 : 0,
    is_primary: false,
    title: `Recording ${id}`,
    title_auto: null,
    started_at: '2026-05-31T08:00:00Z',
    sport_type: 'cycling',
    is_electric: false,
    is_indoor: false,
    is_virtual: false,
    distance_m: 1000,
    elapsed_time_s: 600,
    field_richness: 2,
    source_device: 'Device A',
    source: null,
    original_file_format: 'fit',
    has_gps: true,
    elevation_gain_m: null,
    elevation_loss_m: null,
  }
}

const group = (id: string, ...members: RecordingGroupMember[]) => ({ id, members }) as RecordingGroup

const text = (key: string) => i18n.t(`workshopOperations.${key}`)
const button = (key: string) => screen.getByRole('button', { name: text(key) })

const renderPanel = (...groups: RecordingGroup[]) => renderWithClient(<DuplicateReviewPanel groups={groups} />)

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
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      observe() {}
      disconnect() {}
    },
  )
})
afterEach(() => vi.unstubAllGlobals())

describe('cards of the recording groups', () => {
  it('highlights no action, also while the editor needs a sport first', () => {
    renderPanel(group('g1', member('a'), { ...member('b'), sport_type: 'hiking' }), group('g2', member('c')))
    const buttons = screen.getAllByRole('button')
    expect(buttons.filter(b => /(^|\s)bg-accent-DEFAULT(\s|$)/.test(b.className))).toEqual([])
    const [blocked, open] = screen.getAllByRole('button', { name: text('duplicateReview.openEditor') })
    expect(blocked).toBeDisabled()
    expect(blocked).toHaveAttribute('title', text('duplicateReview.chooseSportFirstTitle'))
    expect(open).toBeEnabled()
    expect(screen.getByText(text('duplicateReview.groupedHint'))).toBeInTheDocument()
  })

  it('names the number of recordings once, next to the time difference', () => {
    renderPanel(group('g1', member('a'), { ...member('b'), started_at: '2026-05-31T08:05:00Z' }))
    const count = i18n.t('workshopOperations.duplicateReview.recordingCount', { count: 2 })
    expect(screen.getAllByText(count, { exact: false })).toHaveLength(1)
    expect(
      screen.getByText(i18n.t('workshopOperations.duplicateReview.timeDifference', { count: 5 })),
    ).toBeInTheDocument()
  })

  it('says that there are no groups yet', () => {
    renderPanel()
    expect(screen.getByText(text('duplicateReview.empty'))).toBeInTheDocument()
    expect(screen.queryByText(text('duplicateReview.groupedHint'))).not.toBeInTheDocument()
  })
})

describe('dissolving a group in the overview', () => {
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
    await waitFor(() => expect(screen.queryByText('Recording a')).not.toBeInTheDocument())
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
    expect(screen.getByText('Recording a')).toBeInTheDocument()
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
    expect(screen.getByText('Recording a')).toBeInTheDocument()
  })

  it('drops the card when the refresh shows that the group is gone already', async () => {
    vi.mocked(dissolveRecordingGroup).mockRejectedValue(new ApiError(404, '', { status: 404 }))
    const load = vi
      .fn()
      .mockResolvedValueOnce([group('g1', member('a'), member('b'))])
      .mockResolvedValue([])
    const Overview = () => {
      const { data } = useQuery<RecordingGroup[]>({ queryKey: ['recording-groups'], queryFn: load })
      return data && <DuplicateReviewPanel groups={data} />
    }
    const client = renderWithClient(<Overview />)
    cacheRecordingDetails(client)
    client.setQueryData(['recording-group', 'g1'], {})
    await screen.findByText('Recording a')
    fireEvent.click(button('recordingGroup.dissolveGroup'))
    fireEvent.click(button('recordingGroup.confirmDissolveYes'))
    await waitFor(() => expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    await waitFor(() => expect(screen.queryByText('Recording a')).not.toBeInTheDocument())
    expect(load).toHaveBeenCalledTimes(2)
    expect(client.getQueryState(['recording-group', 'g1'])?.isInvalidated).toBe(true)
    expectMemberDetailsInvalidated(client)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})
