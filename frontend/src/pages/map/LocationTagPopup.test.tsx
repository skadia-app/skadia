import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { apiDownload } from '@/api/client'
import { listActivityPhotos } from '@/api/activityPhotos'
import { fetchTagActivities, type Tag } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import { LocationTagPopup } from './LocationTagPopup'

vi.mock('@/lib/useUnitFormatters', () => ({ useUnitFormatters: () => ({}) }))
vi.mock('@/api/client', () => ({ apiDownload: vi.fn() }))
vi.mock('@/api/tags', () => ({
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
      preview_url: '/photos/photo/preview',
      full_url: '/photos/photo/full',
      original_filename: 'photo.jpg',
    },
    {
      id: 'clip',
      thumb_url: '/photos/clip/thumb',
      preview_url: '/photos/clip/preview',
      full_url: '/photos/clip/full',
      content_type: 'video/mp4',
    },
  ]),
}))

function renderPopup(tag: Tag) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <LocationTagPopup selectedLocationTag={tag} onClose={vi.fn()} />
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
    expect(apiDownload).toHaveBeenCalledWith('/photos/photo/thumb')
    fireEvent.click(thumb)
    await waitFor(() => expect(apiDownload).toHaveBeenCalledWith('/photos/photo/full'))
    fireEvent.click(screen.getByAltText('photo.jpg'))
    fireEvent.click(clip)
    await waitFor(() => expect(apiDownload).toHaveBeenCalledWith('/photos/clip/full'))
    const player = container.querySelector('video')
    expect(player).toHaveAttribute('controls')
    fireEvent.click(player!)
    expect(player).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: i18n.t('common.close') }))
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
