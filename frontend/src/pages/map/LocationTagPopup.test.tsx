import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import { apiDownload } from '@/api/client'
import type { Tag } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import { LocationTagPopup } from './LocationTagPopup'

vi.mock('@/lib/useUnitFormatters', () => ({ useUnitFormatters: () => ({}) }))
vi.mock('@/api/client', () => ({ apiDownload: vi.fn() }))
vi.mock('@/api/tags', () => ({
  fetchTagActivities: async () => [{ id: 'activity', started_at: '2025-01-01T10:00:00Z' }],
}))
vi.mock('@/api/activityPhotos', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/activityPhotos')>()),
  listActivityPhotos: async () => [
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
  ],
}))

it('opens photos and playable videos from the same location gallery through the API client', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const tag = { id: 'tag', name: 'Test', color: '#ffffff' } as Tag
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
    const { container } = render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <LocationTagPopup selectedLocationTag={tag} tagActivitiesVersion={0} onClose={vi.fn()} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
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
    cleanup()
    vi.unstubAllGlobals()
  }
})
