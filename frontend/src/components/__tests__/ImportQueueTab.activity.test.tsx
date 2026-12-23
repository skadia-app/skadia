import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ActivityPreview } from '@/api/activitySummary'
import type { ImportQueueItem } from '@/api/importQueue'
import { i18n } from '@/i18n/i18n'
import ImportQueueTab from '../ImportQueueTab'

const mocks = vi.hoisted(() => ({
  fetchImportQueue: vi.fn(),
  resolveSportConflict: vi.fn(),
  apiFetch: vi.fn(),
}))

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({
    layer: { source_kind: 'raster_tiles', url_template: 'https://tiles.example/{z}/{x}/{y}.png', attribution: 'Map' },
  }),
}))

vi.mock('@/api/importQueue', () => ({
  fetchImportQueue: mocks.fetchImportQueue,
  assignQueueItem: vi.fn(),
  patchQueueItem: vi.fn(),
  deleteQueueItem: vi.fn(),
  resolvePdfQueueItem: vi.fn(),
  fetchIgnoredPhotoCount: vi.fn(async () => 0),
  clearIgnoredPhotos: vi.fn(),
}))

vi.mock('@/api/sportConflict', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/sportConflict')>()),
  resolveSportConflict: mocks.resolveSportConflict,
}))

vi.mock('@/lib/auth', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/auth')>()),
  apiFetch: mocks.apiFetch,
}))

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))

function renderQueue(item: ImportQueueItem) {
  mocks.fetchImportQueue.mockResolvedValue([item])
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<ImportQueueTab />, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>{children}</MemoryRouter>
      </QueryClientProvider>
    ),
  })
}

const outdoorRide: ActivityPreview = {
  id: 'activity-1',
  title: 'Runde am See',
  title_is_manual: true,
  started_at: '2026-05-10T08:30:00Z',
  timezone: 'UTC',
  sport_type: 'cycling',
  sub_type: 'mountain',
  is_electric: true,
  is_indoor: false,
  is_virtual: false,
  has_gps: true,
  start_city: 'Nordstadt',
  end_city: 'Südstadt',
  distance_m: 42_500,
  elevation_gain_m: 620,
  moving_time_s: 5400,
  avg_speed_ms: 7.87,
  avg_heart_rate: 146,
  track_geojson: '{"type":"LineString","coordinates":[[1,1],[1.01,1.02],[1.03,1.01]]}',
}

const indoorSession: ActivityPreview = {
  id: 'activity-1',
  title: null,
  title_auto: 'Einheit am Abend',
  started_at: '2026-05-10T18:00:00Z',
  timezone: 'UTC',
  sport_type: 'training',
  is_electric: false,
  is_indoor: true,
  is_virtual: false,
  has_gps: false,
  elapsed_time_s: 2700,
  avg_heart_rate: 118,
  avg_power_w: 90,
}

const conflict = (activity_summary?: ActivityPreview, platform = 'cycling'): ImportQueueItem => ({
  id: 'queue-1',
  item_type: 'sport_conflict',
  status: 'pending',
  filename: 'upload.fit',
  created_at: '2026-05-31T10:00:00Z',
  activity_summary,
  metadata: {
    activity_id: 'activity-1',
    platform_source: 'strava',
    platform_sport: platform,
    file_source: 'gpx',
    file_sport: 'running',
  },
})

describe('ImportQueueTab activity context', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    mocks.fetchImportQueue.mockReset()
    mocks.apiFetch.mockReset()
    mocks.resolveSportConflict.mockReset()
    mocks.resolveSportConflict.mockResolvedValue({ status: 'resolved' })
  })

  it('shows what the conflict is about and which sport is stored', async () => {
    const { container } = renderQueue(conflict(outdoorRide))

    const link = await screen.findByRole('link', { name: 'Runde am See' })
    expect(link).toHaveAttribute('href', '/activities/activity-1')
    expect(link).toHaveAttribute('target', '_blank')
    expect(screen.getByText(/05\/10\/2026, 08:30/)).toBeInTheDocument()
    expect(screen.getByText('Imported on May 31, 2026')).toBeInTheDocument()
    expect(screen.getByText('Nordstadt → Südstadt')).toBeInTheDocument()
    expect(screen.getByText('42.5 km · +620 m · 1h 30min')).toBeInTheDocument()
    expect(screen.getByText(/km\/h · 146 bpm/)).toBeInTheDocument()

    // The small picture shows the track and requests no map tiles.
    expect(container.querySelectorAll('polyline')).toHaveLength(2)
    expect(container.querySelector('image')).toBeNull()

    expect(screen.getByRole('button', { name: /^GPX file Running/ })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /^Keep current Cycling .* · Electric assist$/ }))
    await waitFor(() => expect(mocks.resolveSportConflict).toHaveBeenCalledWith('activity-1', undefined))
  })

  it('shows duration, heart rate and power of a session without GPS', async () => {
    const { container } = renderQueue(conflict(indoorSession))

    expect(await screen.findByRole('link', { name: 'Einheit am Abend' })).toBeInTheDocument()
    expect(screen.getByText('45min')).toBeInTheDocument()
    expect(screen.getByText('118 bpm · 90 W')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Keep current Training · Indoor' })).toBeInTheDocument()
    expect(container.querySelector('polyline')).toBeNull()
  })

  it('opens the dialog with the activity already known instead of loading it', async () => {
    renderQueue(conflict(outdoorRide, 'training'))

    fireEvent.click(await screen.findByRole('button', { name: /^Strava Training/ }))

    const dialog = within(await screen.findByRole('dialog', { name: 'Sport type conflict' }))
    expect(dialog.getByText('Runde am See')).toBeInTheDocument()
    expect(dialog.getByText('42.5 km · +620 m · 1h 30min')).toBeInTheDocument()
    expect(dialog.getByText(/can't be applied as is/)).toBeInTheDocument()
    expect(mocks.apiFetch).not.toHaveBeenCalled()
  })

  it('shows the other activity of a possible duplicate', async () => {
    renderQueue({
      id: 'queue-2',
      item_type: 'duplicate',
      status: 'pending',
      filename: 'upload.fit',
      created_at: '2026-05-31T10:00:00Z',
      activity_summary: outdoorRide,
      metadata: { duplicate_of: 'activity-1', duplicate_of_title: 'Older name' },
    })

    expect(await screen.findByRole('link', { name: 'Runde am See' })).toHaveAttribute('target', '_blank')
    expect(screen.getByText('upload.fit')).toBeInTheDocument()
    expect(screen.getByText(/2026.* · Cycling .* · Electric assist$/)).toBeInTheDocument()
    expect(screen.getByText('42.5 km · +620 m · 1h 30min')).toBeInTheDocument()
    expect(screen.queryByText('Older name')).not.toBeInTheDocument()
  })
})
