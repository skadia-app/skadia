import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { listActivityPhotos, type ActivityPhoto } from '@/api/activityPhotos'
import { i18n } from '@/i18n/i18n'
import { ModalProvider } from '@/lib/modal'
import { ToastProvider } from '@/lib/toast'
import ActivityPhotoSection from './ActivityPhotoSection'

vi.mock('@/api/activityPhotos', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/activityPhotos')>()),
  listActivityPhotos: vi.fn(),
}))
vi.mock('@/components/AuthenticatedImage', () => ({
  default: ({ src, alt }: { src: string; alt: string }) => <img src={src} alt={alt} />,
}))

const photo: ActivityPhoto = {
  id: 'photo-1',
  user_id: 'user-1',
  original_filename: 'sample.jpg',
  content_type: 'image/jpeg',
  file_size_bytes: 1,
  lat: 45.5,
  lng: 7.25,
  created_at: '2026-05-10T10:00:00Z',
  thumb_url: '/thumb',
  card_url: '/card',
  preview_url: '/preview',
  full_url: '/full',
}

describe('place of a photo', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  it.each([
    ['manual', '45.50000, 7.25000(placed by hand)'],
    ['activity_track', '45.50000, 7.25000(Track)'],
    ['exif', '45.50000, 7.25000(EXIF)'],
    [undefined, '45.50000, 7.25000'],
  ] as const)('names the source %s', async (location_source, want) => {
    vi.mocked(listActivityPhotos).mockResolvedValue([{ ...photo, location_source }])
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ToastProvider>
          <ModalProvider>
            <ActivityPhotoSection activityId="activity-1" />
          </ModalProvider>
        </ToastProvider>
      </QueryClientProvider>,
    )
    const tile = await screen.findByAltText('sample.jpg')
    expect(tile).toHaveAttribute('src', '/card')
    await userEvent.click(tile)
    expect(screen.getByText(/45\.50000/).textContent).toBe(want)
  })
})
