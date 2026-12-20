import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import {
  deleteMarkerImage,
  listCustomMapMarkers,
  listCustomMaps,
  uploadMarkerImage,
  type CustomMapMarker,
} from '@/api/customMaps'
import { i18n } from '@/i18n/i18n'
import { ToastProvider } from '@/lib/toast'
import { ToastContainer } from './Toast'
import CustomMapsPanel from './CustomMapsPanel'

vi.mock('@/api/customMaps', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/customMaps')>()),
  listCustomMaps: vi.fn(),
  listCustomMapMarkers: vi.fn(),
  uploadMarkerImage: vi.fn(),
  deleteMarkerImage: vi.fn(),
}))

vi.mock('@/lib/modal', () => ({ useModal: () => ({ openModal: vi.fn() }) }))
vi.mock('@/components/AuthenticatedImage', () => ({
  default: ({ src, alt }: { src: string; alt: string }) => <img src={src} alt={alt} />,
}))

const marker: CustomMapMarker = {
  id: 'marker-1',
  map_id: 'map-1',
  user_id: 'user-1',
  name: 'Synthetic marker',
  lat: 1,
  lng: 2,
  color: '#F97316',
  image_file_id: 'original-image',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
}

let client: QueryClient

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.clearAllMocks()
  client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  vi.mocked(listCustomMaps).mockResolvedValue([
    {
      id: 'map-1',
      user_id: 'user-1',
      name: 'Synthetic map',
      color: '#F97316',
      is_visible: true,
      sort_order: 0,
      marker_count: 1,
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    },
  ])
  vi.mocked(listCustomMapMarkers).mockResolvedValue([marker])
  vi.mocked(uploadMarkerImage).mockRejectedValue(new Error('Synthetic upload failure'))
  vi.mocked(deleteMarkerImage).mockRejectedValue(new Error('Synthetic deletion failure'))
})

afterEach(() => {
  cleanup()
  client.clear()
  vi.useRealTimers()
})

describe('custom marker image errors', () => {
  it.each([
    ['upload', 'Image upload failed'],
    ['delete', 'Removing the image failed'],
  ] as const)('keeps a failed %s visible until acknowledged without changing the image', async (operation, title) => {
    render(
      <QueryClientProvider client={client}>
        <ToastProvider>
          <CustomMapsPanel onAddMarkerMode={vi.fn()} addMarkerModeMapID={null} onClose={vi.fn()} />
          <ToastContainer />
        </ToastProvider>
      </QueryClientProvider>,
    )
    fireEvent.click(await screen.findByText('Synthetic map'))
    fireEvent.click(await screen.findByRole('button', { name: 'Synthetic marker' }))
    const dialog = screen.getByRole('dialog')
    const previousImage = within(dialog).getByRole('presentation').getAttribute('src')

    vi.useFakeTimers()
    await act(async () => {
      if (operation === 'upload') {
        fireEvent.change(screen.getByLabelText('Replace image'), {
          target: { files: [new File(['synthetic image'], 'replacement.png', { type: 'image/png' })] },
        })
      } else {
        fireEvent.click(screen.getByRole('button', { name: 'Remove image' }))
      }
      await vi.advanceTimersByTimeAsync(1)
    })

    expect(screen.getByRole('alert')).toHaveTextContent(title)
    expect(screen.getAllByRole('alert')).toHaveLength(1)
    expect(client.getQueryData(['custom-map-markers', 'map-1'])).toEqual([marker])
    expect(within(dialog).getByRole('presentation')).toHaveAttribute('src', previousImage)
    expect(screen.getByRole('button', { name: 'Remove image' })).toBeEnabled()
    expect(screen.getByDisplayValue('Synthetic marker')).toBeInTheDocument()

    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000)
    })
    expect(screen.getByRole('alert')).toHaveTextContent(title)
    fireEvent.click(within(screen.getByRole('alert')).getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})
