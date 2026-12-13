import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { updateCustomMapMarker } from '@/api/customMaps'
import { i18n } from '@/i18n/i18n'
import CustomMapsPanel from './CustomMapsPanel'

// Values stored before colors were checked.
vi.mock('@/api/customMaps', () => ({
  listCustomMaps: vi.fn(async () => [
    {
      id: 'map-1',
      user_id: 'u',
      name: 'Stored map',
      description: null,
      color: 'blue',
      is_visible: true,
      sort_order: 0,
      marker_count: 1,
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    },
  ]),
  listCustomMapMarkers: vi.fn(async () => [
    {
      id: 'marker-1',
      map_id: 'map-1',
      user_id: 'u',
      name: 'Stored marker',
      description: null,
      lat: 46.5,
      lng: 9.5,
      color: 'red',
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    },
  ]),
  createCustomMap: vi.fn(),
  updateCustomMap: vi.fn(),
  deleteCustomMap: vi.fn(),
  createCustomMapMarker: vi.fn(),
  updateCustomMapMarker: vi.fn(async () => ({})),
  deleteCustomMapMarker: vi.fn(),
  uploadMarkerImage: vi.fn(),
}))

vi.mock('@/lib/modal', () => ({ useModal: () => ({ openModal: vi.fn() }) }))

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))

describe('CustomMapsPanel with stored colors that are not hex colors', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    vi.mocked(updateCustomMapMarker).mockClear()
  })

  it('saves an edited marker with the default color', async () => {
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <CustomMapsPanel onAddMarkerMode={vi.fn()} addMarkerModeMapID={null} onClose={vi.fn()} />
      </QueryClientProvider>,
    )

    fireEvent.click(await screen.findByText('Stored map'))
    fireEvent.click(await screen.findByRole('button', { name: 'Stored marker' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Save' }))

    await waitFor(() => expect(updateCustomMapMarker).toHaveBeenCalledTimes(1))
    expect(vi.mocked(updateCustomMapMarker).mock.calls[0][2]).toMatchObject({ color: '#F97316' })
  })
})
