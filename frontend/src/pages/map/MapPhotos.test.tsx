import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { PhotoLightbox } from './MapPhotos'

vi.mock('@/components/AuthenticatedImage', () => ({
  default: ({ src, alt }: { src: string; alt: string }) => <img src={src} alt={alt} />,
}))

it('shows the preview of a photo in the large view', () => {
  render(
    <PhotoLightbox
      selectedPhoto={{ id: 'p1', activity_title: 'Sample ride', lat: 1, lng: 1, thumb_url: '/photos/p1/thumb' }}
      onClose={() => {}}
    />,
  )
  expect(screen.getByAltText('Sample ride')).toHaveAttribute('src', '/photos/p1/preview')
})
