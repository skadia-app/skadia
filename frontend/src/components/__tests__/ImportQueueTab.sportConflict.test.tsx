import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ImportQueueTab from '../ImportQueueTab'
import type { ActivityPreview } from '@/api/activitySummary'
import type { ImportQueueItem } from '@/api/importQueue'
import { ApiError } from '@/api/client'
import { INVALID_SPORT_TUPLE_CODE } from '@/api/sportConflict'
import { i18n } from '@/i18n/i18n'
import { sportConflictTupleLabel, type SportConflictSourceTuple } from '@/lib/sportConflict'

const mocks = vi.hoisted(() => ({
  fetchImportQueue: vi.fn(),
  deleteQueueItem: vi.fn(),
  resolveSportConflict: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

vi.mock('@/api/importQueue', () => ({
  fetchImportQueue: mocks.fetchImportQueue,
  assignQueueItem: vi.fn(),
  patchQueueItem: vi.fn(),
  deleteQueueItem: mocks.deleteQueueItem,
  resolvePdfQueueItem: vi.fn(),
  fetchIgnoredPhotoCount: vi.fn(async () => 0),
  clearIgnoredPhotos: vi.fn(),
}))

vi.mock('@/api/gear', () => ({
  fetchGear: vi.fn(async () => []),
}))

vi.mock('@/api/sportConflict', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/sportConflict')>()),
  resolveSportConflict: mocks.resolveSportConflict,
}))

vi.mock('@/api/activities', () => ({
  fetchActivities: vi.fn(async () => ({ activities: [] })),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

let queryClient: QueryClient

function wrapper({ children }: { children: ReactNode }) {
  return (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  )
}

const activity: ActivityPreview = {
  id: 'activity-1',
  title: 'Synthetic outing',
  title_is_manual: true,
  started_at: '2026-05-30T08:00:00Z',
  sport_type: 'walking',
  is_electric: false,
  is_indoor: false,
  is_virtual: false,
  has_gps: false,
}

type Tuple = Partial<SportConflictSourceTuple> & { sportType: string }

// Mirrors the metadata the importers store: every field present, false modifiers included.
function conflictItem(platform: Tuple, file: Tuple): ImportQueueItem {
  return {
    id: 'queue-1',
    item_type: 'sport_conflict',
    status: 'pending',
    filename: 'upload.fit',
    created_at: '2026-05-31T10:00:00Z',
    activity_summary: activity,
    metadata: {
      activity_id: 'activity-1',
      platform_source: 'strava',
      platform_sport: platform.sportType,
      platform_sub_type: platform.subType ?? '',
      platform_is_electric: platform.isElectric ?? false,
      platform_is_indoor: platform.isIndoor ?? false,
      platform_is_virtual: platform.isVirtual ?? false,
      file_source: 'fit',
      file_sport: file.sportType,
      file_sub_type: file.subType ?? '',
      file_is_electric: file.isElectric ?? false,
      file_is_indoor: file.isIndoor ?? false,
      file_is_virtual: file.isVirtual ?? false,
    },
  }
}

const label = (tuple: Tuple) =>
  sportConflictTupleLabel(
    { subType: '', isElectric: false, isIndoor: false, isVirtual: false, ...tuple } as SportConflictSourceTuple,
    'en',
  )

async function renderQueue(item: ImportQueueItem) {
  mocks.fetchImportQueue.mockResolvedValue([item])
  render(<ImportQueueTab />, { wrapper })
  await screen.findByRole('link', { name: activity.title ?? '' })
}

describe('ImportQueueTab sport conflict tuples', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    mocks.deleteQueueItem.mockReset()
    mocks.fetchImportQueue.mockReset()
    mocks.resolveSportConflict.mockReset()
    mocks.resolveSportConflict.mockResolvedValue({ status: 'resolved' })
    mocks.addToast.mockReset()
  })

  it('names the parts that the recompute after the answer leaves out', async () => {
    mocks.resolveSportConflict.mockResolvedValue({ status: 'resolved', skipped_scopes: ['summits', 'surfaces'] })
    const platform = { sportType: 'cycling', subType: 'mountain' }
    const file = { sportType: 'cycling', subType: 'road' }
    await renderQueue(conflictItem(platform, file))

    fireEvent.click(screen.getByRole('button', { name: `FIT file ${label(file)}` }))

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'info',
          message: 'Not recomputed because not available on this server: Summits & passes and Surface types.',
        }),
      ),
    )
  })

  it('offers both sides when only the subtype differs and submits the chosen subtype', async () => {
    const platform = { sportType: 'cycling', subType: 'mountain' }
    const file = { sportType: 'cycling', subType: 'road' }
    await renderQueue(conflictItem(platform, file))

    expect(screen.queryByText(/No contradiction/)).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: `Strava ${label(platform)}` })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: `FIT file ${label(file)}` }))

    await waitFor(() => expect(mocks.resolveSportConflict).toHaveBeenCalledTimes(1))
    expect(mocks.resolveSportConflict).toHaveBeenCalledWith('activity-1', {
      sport_type: 'cycling',
      sub_type: 'road',
      is_electric: false,
      is_indoor: false,
      is_virtual: false,
    })
  })

  it('offers both sides when only a modifier differs and clears it when choosing the side without it', async () => {
    const platform = { sportType: 'cycling', subType: 'mountain', isElectric: true }
    const file = { sportType: 'cycling', subType: 'mountain' }
    await renderQueue(conflictItem(platform, file))

    expect(screen.queryByText(/No contradiction/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: `FIT file ${label(file)}` }))

    await waitFor(() => expect(mocks.resolveSportConflict).toHaveBeenCalledTimes(1))
    expect(mocks.resolveSportConflict).toHaveBeenCalledWith('activity-1', {
      sport_type: 'cycling',
      sub_type: 'mountain',
      is_electric: false,
      is_indoor: false,
      is_virtual: false,
    })
  })

  it('submits subtype and modifiers of the chosen side when sport types differ', async () => {
    const platform = { sportType: 'running', subType: 'treadmill', isIndoor: true }
    const file = { sportType: 'cycling', subType: 'road', isVirtual: true }
    await renderQueue(conflictItem(platform, file))

    fireEvent.click(screen.getByRole('button', { name: `Strava ${label(platform)}` }))
    await waitFor(() => expect(mocks.resolveSportConflict).toHaveBeenCalledTimes(1))
    expect(mocks.resolveSportConflict).toHaveBeenLastCalledWith('activity-1', {
      sport_type: 'running',
      sub_type: 'treadmill',
      is_electric: false,
      is_indoor: true,
      is_virtual: false,
    })

    fireEvent.click(screen.getByRole('button', { name: `FIT file ${label(file)}` }))
    await waitFor(() => expect(mocks.resolveSportConflict).toHaveBeenCalledTimes(2))
    expect(mocks.resolveSportConflict).toHaveBeenLastCalledWith('activity-1', {
      sport_type: 'cycling',
      sub_type: 'road',
      is_electric: false,
      is_indoor: false,
      is_virtual: true,
    })
  })

  it('keeps a virtual activity virtual with a source that does not name it', async () => {
    const item = conflictItem({ sportType: 'running' }, { sportType: 'cycling', isVirtual: true })
    if (item.activity_summary) item.activity_summary = { ...item.activity_summary, is_virtual: true }
    await renderQueue(item)

    fireEvent.click(screen.getByRole('button', { name: `Strava ${label({ sportType: 'running', isVirtual: true })}` }))
    await waitFor(() =>
      expect(mocks.resolveSportConflict).toHaveBeenCalledWith(
        'activity-1',
        expect.objectContaining({ sport_type: 'running', is_virtual: true }),
      ),
    )
  })

  it('keeps the current sport instead of offering to discard the conflict', async () => {
    await renderQueue(conflictItem({ sportType: 'cycling' }, { sportType: 'running' }))

    expect(screen.queryByRole('button', { name: 'Discard' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: `Keep current ${label({ sportType: 'walking' })}` }))

    await waitFor(() => expect(mocks.resolveSportConflict).toHaveBeenCalledWith('activity-1', undefined))
  })

  it('refreshes the activity and the lists that show its sport after an answer', async () => {
    const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
    await renderQueue(conflictItem({ sportType: 'cycling' }, { sportType: 'running' }))

    fireEvent.click(screen.getByRole('button', { name: `Strava ${label({ sportType: 'cycling' })}` }))

    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ['activity', 'activity-1'] }))
    for (const key of ['activities', 'recording-group', 'activity-children', 'import-queue', 'import-queue-count']) {
      expect(invalidate).toHaveBeenCalledWith({ queryKey: [key] })
    }
  })

  it('removes the entry of an activity that no longer exists without answering it', async () => {
    const item = { ...conflictItem({ sportType: 'cycling' }, { sportType: 'running' }), activity_summary: undefined }
    mocks.fetchImportQueue.mockResolvedValue([item])
    render(<ImportQueueTab />, { wrapper })

    expect(await screen.findByText(/activity no longer exists/)).toBeInTheDocument()
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^Strava/ })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Discard' }))

    await waitFor(() => expect(mocks.deleteQueueItem).toHaveBeenCalledWith('queue-1'))
    expect(mocks.resolveSportConflict).not.toHaveBeenCalled()
  })

  it('only offers to close a conflict the server calls settled', async () => {
    const tuple = { sportType: 'cycling', subType: 'road' }
    await renderQueue({ ...conflictItem(tuple, tuple), settled: true })

    expect(screen.getByText(/No contradiction/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^Strava/ })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Resolve' }))

    await waitFor(() => expect(mocks.resolveSportConflict).toHaveBeenCalledWith('activity-1', undefined))
  })

  it('offers one answer when both sources agree but the activity has another sport', async () => {
    const tuple = { sportType: 'cycling', subType: 'road' }
    await renderQueue(conflictItem(tuple, tuple))

    expect(screen.queryByText(/No contradiction/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: `Strava · FIT file ${label(tuple)}` }))

    await waitFor(() =>
      expect(mocks.resolveSportConflict).toHaveBeenCalledWith(
        'activity-1',
        expect.objectContaining({ sport_type: 'cycling', sub_type: 'road' }),
      ),
    )
  })

  it('opens the sport picker for a non-selectable side instead of submitting it', async () => {
    const platform = { sportType: 'training', isIndoor: true }
    const file = { sportType: 'running', subType: 'street' }
    const item = conflictItem(platform, file)
    await renderQueue(item)

    expect(screen.queryByRole('button', { name: `Strava ${label(platform)}` })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: `Strava ${label(platform)} Choose a specific sport` }))

    expect(await screen.findByText(/can't be applied as is/)).toBeInTheDocument()
    expect(mocks.resolveSportConflict).not.toHaveBeenCalled()
  })

  it('shows an actionable message and opens the picker when the API rejects the tuple', async () => {
    mocks.resolveSportConflict.mockRejectedValue(
      new ApiError(400, 'non-selectable sport tuple', { code: INVALID_SPORT_TUPLE_CODE }),
    )
    const platform = { sportType: 'cycling', subType: 'road' }
    await renderQueue(conflictItem(platform, { sportType: 'running' }))

    fireEvent.click(screen.getByRole('button', { name: `Strava ${label(platform)}` }))

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          message: "This sport can't be applied as is. Choose a specific sport.",
        }),
      ),
    )
    expect(await screen.findByRole('button', { name: 'Apply' })).toBeInTheDocument()
  })

  it('drops unregistered response details and proxy text for other errors', async () => {
    const platform = { sportType: 'cycling', subType: 'road' }
    mocks.resolveSportConflict.mockRejectedValueOnce(
      new ApiError(500, 'private body', { detail: 'synthetic-private-label' }),
    )
    await renderQueue(conflictItem(platform, { sportType: 'running' }))

    fireEvent.click(screen.getByRole('button', { name: `Strava ${label(platform)}` }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenLastCalledWith(
        expect.objectContaining({ type: 'error', message: i18n.t('importsPage.diagnostics.failed') }),
      ),
    )

    mocks.resolveSportConflict.mockRejectedValueOnce(new ApiError(502, '<html>bad gateway</html>'))
    fireEvent.click(screen.getByRole('button', { name: `Strava ${label(platform)}` }))
    await waitFor(() => expect(mocks.addToast).toHaveBeenCalledTimes(2))
    const message = mocks.addToast.mock.calls[1][0].message as string
    expect(message).not.toContain('API error')
    expect(message).not.toContain('bad gateway')
    expect(screen.queryByRole('button', { name: 'Apply' })).not.toBeInTheDocument()
  })

  it('keeps offering the only side of legacy single-source metadata', async () => {
    const item: ImportQueueItem = {
      id: 'queue-legacy',
      item_type: 'sport_conflict',
      status: 'pending',
      filename: 'upload.fit',
      created_at: '2026-05-31T10:00:00Z',
      activity_summary: activity,
      metadata: { activity_id: 'activity-1', platform_sport: 'cycling', platform_source: 'strava' },
    }
    await renderQueue(item)

    fireEvent.click(screen.getByRole('button', { name: `Strava ${label({ sportType: 'cycling' })}` }))
    await waitFor(() =>
      expect(mocks.resolveSportConflict).toHaveBeenCalledWith('activity-1', {
        sport_type: 'cycling',
        sub_type: undefined,
        is_electric: false,
        is_indoor: false,
        is_virtual: false,
      }),
    )
  })
})
