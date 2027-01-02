import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { apiClient, apiDownload } from '@/api/client'
import { listActivityPhotos } from '@/api/activityPhotos'
import { clearTagCoverImage, fetchTagActivities, type Tag } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import { LocationTagPopup } from './LocationTagPopup'

vi.mock('@/lib/useUnitFormatters', () => ({ useUnitFormatters: () => ({}) }))
vi.mock('@/api/client', () => ({ apiClient: vi.fn(), apiDownload: vi.fn() }))
vi.mock('@/api/tags', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tags')>()),
  clearTagCoverImage: vi.fn(),
  fetchTagActivities: vi.fn(async () => [
    { id: 'activity', started_at: '2025-01-01T10:00:00Z', tagged_activity_ids: ['activity'] },
  ]),
}))
vi.mock('@/api/activityPhotos', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/activityPhotos')>()),
  listActivityPhotos: vi.fn(async () => [
    {
      id: 'photo',
      thumb_url: '/photos/photo/thumb',
      card_url: '/photos/photo/card',
      preview_url: '/photos/photo/preview',
      full_url: '/photos/photo/full',
      original_filename: 'photo.jpg',
    },
    {
      id: 'clip',
      original_filename: 'clip',
      thumb_url: '/photos/clip/thumb',
      card_url: '/photos/clip/card',
      preview_url: '/photos/clip/preview',
      full_url: '/photos/clip/full',
      content_type: 'video/mp4',
    },
  ]),
}))

function renderPopup(
  tag: Tag,
  onClose = vi.fn(),
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
) {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <LocationTagPopup selectedLocationTag={tag} onClose={onClose} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const rows = (count: number, taggedIds: (id: string) => string[]) =>
  Array.from({ length: count }, (_, i) => ({
    id: `act-${i}`,
    title: `Ride ${i}`,
    started_at: '2025-01-01T10:00:00Z',
    sport_type: 'cycling',
    tagged_activity_ids: taggedIds(`act-${i}`),
  }))

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

afterEach(() => {
  cleanup()
  vi.mocked(listActivityPhotos).mockClear()
})

it('drops the previous cover ID when the server omits it after removal', async () => {
  const client = new QueryClient()
  const cleared = { id: 'a', name: 'Point', color: '#ffffff', activity_count: 0 } as Tag
  const zone = { id: 'zone', tag_id: 'a', zone_type: 'circle' as const, radius_m: 50, created_at: '', updated_at: '' }
  const tag = { ...cleared, zone, cover_file_id: 'photo' }
  client.setQueryData(['tags'], [tag])
  vi.mocked(apiDownload).mockRejectedValueOnce(new Error('missing image'))
  vi.mocked(clearTagCoverImage).mockResolvedValueOnce(cleared)
  renderPopup(tag, vi.fn(), client)
  fireEvent.click(screen.getByTitle(i18n.t('map.locationTags.removeCoverImage')))
  await waitFor(() => expect(client.getQueryData(['tags'])).toEqual([{ ...cleared, zone }]))
})

it('focuses and dismisses the named location dialog from the keyboard', () => {
  const close = vi.fn()
  renderPopup({ id: 'a', name: 'Point', color: '#ffffff', activity_count: 0 } as Tag, close)
  const dialog = screen.getByRole('dialog', { name: 'Point' })
  expect(within(dialog).getByRole('button', { name: i18n.t('common.close') })).toHaveFocus()
  fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
  expect(close).toHaveBeenCalledOnce()
})

it('opens photos and playable videos from the same location gallery through the API client', async () => {
  const tag = { id: 'tag', name: 'Test', color: '#ffffff', activity_count: 1 } as Tag
  vi.mocked(apiDownload).mockResolvedValue({ blob: new Blob(), headers: new Headers() })
  const createObjectURL = vi.fn(() => 'blob:photo')
  vi.stubGlobal(
    'URL',
    class extends URL {
      static createObjectURL = createObjectURL
      static revokeObjectURL = vi.fn()
    },
  )
  try {
    const { container } = renderPopup(tag)
    fireEvent.click(await screen.findByText(i18n.t('map.locationTags.galleryCount', { count: 2 })))
    const [thumb, clip] = await screen.findAllByRole('presentation')
    expect(apiDownload).toHaveBeenCalledWith('/photos/photo/card')
    fireEvent.click(thumb)
    await waitFor(() => expect(apiDownload).toHaveBeenCalledWith('/photos/photo/preview'))
    fireEvent.click(screen.getByAltText('photo.jpg'))
    fireEvent.click(clip)
    await waitFor(() => expect(apiDownload).toHaveBeenCalledWith('/photos/clip/full'))
    const player = container.querySelector('video')
    expect(player).toHaveAttribute('controls')
    fireEvent.click(player!)
    expect(player).toBeInTheDocument()
    fireEvent.click(
      within(screen.getByRole('dialog', { name: 'clip' })).getByRole('button', { name: i18n.t('common.close') }),
    )
    expect(player).not.toBeInTheDocument()
  } finally {
    vi.unstubAllGlobals()
  }
})

it('counts all activities of the tag and reads the photos of every recording that carries it once', async () => {
  vi.mocked(fetchTagActivities).mockResolvedValueOnce(rows(2, id => [id, `${id}-device`]))
  renderPopup({ id: 'tag', name: 'Test', color: '#ffffff', activity_count: 1234 } as Tag)
  expect(screen.getByText(i18n.t('map.locationTags.activityCount', { count: 1234 }))).toBeInTheDocument()
  expect(await screen.findByText('2 of 1,234 activities')).toBeInTheDocument()
  await waitFor(() =>
    expect(vi.mocked(listActivityPhotos).mock.calls.flat()).toEqual(['act-0', 'act-0-device', 'act-1', 'act-1-device']),
  )
})

it('limits the photo requests without leaving out an activity', async () => {
  vi.mocked(fetchTagActivities).mockResolvedValueOnce(rows(50, id => [`${id}-a`, `${id}-b`]))
  renderPopup({ id: 'tag', name: 'Test', color: '#ffffff', activity_count: 50 } as Tag)
  await waitFor(() => expect(listActivityPhotos).toHaveBeenCalledTimes(100))
  const read = vi.mocked(listActivityPhotos).mock.calls.flat()
  expect(read.filter(id => /^act-\d+$/.test(id))).toHaveLength(50)
})

it('leads to the activity list if no activity counts', async () => {
  vi.mocked(fetchTagActivities).mockResolvedValueOnce([])
  renderPopup({ id: 'tag', name: 'Test', color: '#ffffff', activity_count: 0 } as Tag)
  expect(await screen.findByRole('link', { name: i18n.t('tagsPage.activities.noneCounted') })).toHaveAttribute(
    'href',
    '/activities?include_tags=tag',
  )
  expect(listActivityPhotos).not.toHaveBeenCalled()
})

const unlocated = [
  { id: 'swim', title: 'Morning laps', sport_type: 'swimming', started_at: '2025-01-02T10:00:00Z' },
  { id: 'lift', title: 'Leg day', sport_type: 'strength_training', started_at: '2025-01-01T10:00:00Z' },
]
const place = { id: 'tag', name: 'Test gym', color: '#ffffff', activity_count: 0 } as Tag
const addButton = () => screen.getByRole('button', { name: i18n.t('indoorAssign.addWithoutGps') })
const assignButton = () => screen.getByRole('button', { name: i18n.t('indoorAssign.assignSelected', { count: 1 }) })
const requests = (path: string) => vi.mocked(apiClient).mock.calls.filter(([called]) => called.startsWith(path))

/** Answers the activity list and the assignment; the rest succeeds. */
function serve({
  list = async () => ({ activities: unlocated }) as unknown,
  assign = async () => undefined as unknown,
  sync = async () => undefined as unknown,
} = {}) {
  vi.mocked(apiClient)
    .mockReset()
    .mockImplementation(<T,>(path: string) => {
      const answer = path.startsWith('/activities?') ? list : path.endsWith('/assign-activities') ? assign : sync
      return answer() as Promise<T>
    })
}

it('assigns activities without GPS and shows them in the refreshed details', async () => {
  let located!: () => void
  serve({ sync: () => new Promise<void>(resolve => (located = resolve)) })
  vi.mocked(fetchTagActivities)
    .mockResolvedValueOnce([])
    .mockResolvedValueOnce([{ ...unlocated[1], tagged_activity_ids: ['lift'] }])
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  client.setQueryData(['tags'], [place])
  renderPopup(place, vi.fn(), client)
  await screen.findByRole('link', { name: i18n.t('tagsPage.activities.noneCounted') })
  expect(apiClient).not.toHaveBeenCalled()

  fireEvent.click(addButton())
  expect(screen.getByRole('heading', { name: i18n.t('indoorAssign.addWithoutGps') })).toHaveFocus()
  const row = await screen.findByRole('checkbox', { name: /Leg day/ })
  expect(row.closest('label')).toHaveAttribute('draggable', 'false')
  expect(screen.getByRole('button', { name: i18n.t('indoorAssign.assign') })).toBeDisabled()
  fireEvent.click(row)
  fireEvent.click(assignButton())

  expect(await screen.findByRole('link', { name: /Leg day/ })).toBeInTheDocument()
  expect(addButton()).toHaveFocus()
  expect(requests('/tags')).toEqual([
    ['/tags/tag/assign-activities', { method: 'POST', body: { activity_ids: ['lift'] } }],
    ['/tags/tag/sync-location', { method: 'POST' }],
  ])
  expect(client.getQueryState(['tags'])?.isInvalidated).toBe(true)

  // A list read before the activities got their position still contains them.
  client.setQueryData(['unlocated-activities'], { activities: unlocated })
  located()
  await waitFor(() => expect(client.getQueryState(['unlocated-activities'])?.isInvalidated).toBe(true))
})

it('sends one assignment, stays open while it runs and keeps the selection after an error', async () => {
  let fail!: (error: Error) => void
  serve({ assign: () => new Promise((_, reject) => (fail = reject)) })
  const onClose = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const invalidate = vi.spyOn(client, 'invalidateQueries')
  renderPopup(place, onClose, client)
  fireEvent.click(addButton())
  const row = await screen.findByRole('checkbox', { name: /Leg day/ })
  fireEvent.click(row)
  const button = assignButton()
  fireEvent.click(button)
  fireEvent.click(button)
  await waitFor(() => expect(button).toBeDisabled())
  expect(row).toBeDisabled()
  const dialog = screen.getByRole('dialog', { name: place.name })
  fireEvent.keyDown(within(dialog).getByRole('heading'), { key: 'Escape' })
  fireEvent.click(dialog.firstElementChild!)
  expect(onClose).not.toHaveBeenCalled()
  expect(requests('/tags/tag/assign-activities')).toHaveLength(1)
  expect(invalidate).not.toHaveBeenCalled()

  fail(new Error('offline'))
  expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('indoorAssign.assignFailed'))
  expect(screen.getByRole('checkbox', { name: /Leg day/ })).toBeChecked()
  expect(assignButton()).toBeEnabled()
  expect(invalidate).toHaveBeenCalledWith({ queryKey: ['tag-activities'] })
  // The server may have saved a part before it failed.
  expect(requests('/tags/tag/sync-location')).toHaveLength(1)

  // The error belongs to this attempt.
  fireEvent.click(screen.getByRole('button', { name: i18n.t('common.back') }))
  fireEvent.click(addButton())
  expect(screen.queryByRole('alert')).toBeNull()
  fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
  expect(onClose).toHaveBeenCalledOnce()
})

it('finishes an assignment after the dialog is gone', async () => {
  let finish!: () => void
  serve({ assign: () => new Promise<void>(resolve => (finish = resolve)) })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const { unmount } = renderPopup(place, vi.fn(), client)
  fireEvent.click(addButton())
  fireEvent.click(await screen.findByRole('checkbox', { name: /Leg day/ }))
  fireEvent.click(assignButton())
  await waitFor(() => expect(requests('/tags/tag/assign-activities')).toHaveLength(1))
  unmount()
  finish()
  await waitFor(() => expect(requests('/tags/tag/sync-location')).toHaveLength(1))
  expect(client.getQueryState(['tag-activities', 'tag'])?.isInvalidated).toBe(true)
})

it('can be closed after an assignment without a connection', async () => {
  serve({ assign: async () => Promise.reject(new TypeError('network')) })
  const onClose = vi.fn()
  renderPopup(place, onClose)
  fireEvent.click(addButton())
  fireEvent.click(await screen.findByRole('checkbox', { name: /Leg day/ }))
  onlineManager.setOnline(false)
  try {
    fireEvent.click(assignButton())
    await screen.findByText(i18n.t('indoorAssign.assignFailed'))
    fireEvent.click(screen.getByRole('button', { name: i18n.t('common.close') }))
    expect(onClose).toHaveBeenCalledOnce()
  } finally {
    onlineManager.setOnline(true)
  }
})

it('keeps the gallery open while activities are added', async () => {
  serve()
  renderPopup(place)
  const gallery = () => screen.findByText(i18n.t('map.locationTags.galleryCount', { count: 2 }))
  fireEvent.click(await gallery())
  const photos = screen.getAllByRole('presentation').length
  fireEvent.click(addButton())
  expect(screen.queryByRole('presentation')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: i18n.t('common.back') }))
  await gallery()
  expect(screen.getAllByRole('presentation')).toHaveLength(photos)
})

it('tells a failed list from an empty one and loads it again', async () => {
  const list = vi.fn<() => Promise<unknown>>().mockRejectedValueOnce(new Error('offline'))
  serve({ list: list.mockResolvedValue({ activities: [] }) })
  renderPopup(place)
  fireEvent.click(addButton())
  expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('tagsPage.activities.loadError'))
  expect(screen.queryByText(i18n.t('indoorAssign.empty'))).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))
  expect(await screen.findByText(i18n.t('indoorAssign.empty'))).toBeInTheDocument()
  expect(list).toHaveBeenCalledTimes(2)
})
