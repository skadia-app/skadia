import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity } from '@/api/types'
import { getRouteDraftFromActivity, type PlannedRoute } from '@/api/routes'
import { reprocessActivity } from '@/api/activities'
import { ApiError } from '@/api/client'
import { revertFusion } from '@/api/fusion'
import { invalidateAfterFusion } from '@/lib/fusionCacheInvalidation'
import { i18n } from '@/i18n/i18n'
import ActivityActionBar from './ActivityActionBar'

const mockReprocessActivity = reprocessActivity as ReturnType<typeof vi.fn>
const mockGetRouteDraftFromActivity = vi.mocked(getRouteDraftFromActivity)
const capabilities = vi.hoisted(() => ({
  features: {
    routing: { configured: true, available: true },
    offline_map: { configured: true, available: false, reason: 'missing_artifacts' },
  },
}))

vi.mock('@/api/activities', () => ({
  reprocessActivity: vi.fn().mockResolvedValue({ job_id: 'job-1' }),
  ungroupActivity: vi.fn().mockResolvedValue(undefined),
}))

vi.mock('@/api/fusion', () => ({
  revertFusion: vi.fn().mockResolvedValue(undefined),
}))

vi.mock('@/lib/fusionCacheInvalidation', () => ({
  invalidateAfterFusion: vi.fn(),
}))

vi.mock('@/lib/useActiveJobs', () => ({
  useActiveJobs: () => ({ isJobActiveForEntity: () => false }),
}))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiDownload: vi.fn(),
}))

vi.mock('@/api/routes', () => ({
  getRouteDraftFromActivity: vi.fn(),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: capabilities }),
}))

const addToast = vi.fn()
vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast }),
}))

vi.mock('@/components/activity/ActivityQuickEditModal', () => ({ default: () => null }))
vi.mock('@/components/activity/ReprocessScopeModal', () => ({
  default: ({ onConfirm }: { onConfirm: (scope: string[]) => void }) => (
    <button onClick={() => onConfirm(['streams'])}>Scope modal</button>
  ),
}))
vi.mock('@/components/SportConflictModal', () => ({ default: () => <div>Sport conflict modal</div> }))

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return (
    <MemoryRouter>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </MemoryRouter>
  )
}

function activity(): Activity {
  return {
    id: 'activity-1',
    user_id: 'user-1',
    title: 'Action test',
    sport_type: 'cycling',
    sub_type: null,
    started_at: '2026-05-18T08:00:00Z',
    elapsed_time_s: 3600,
    has_gps: true,
    is_virtual: false,
    tags: [],
  } as unknown as Activity
}

describe('ActivityActionBar', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
    capabilities.features.routing.available = true
    mockReprocessActivity.mockReset().mockResolvedValue({ job_id: 'job-1' })
    mockGetRouteDraftFromActivity.mockReset()
  })

  it('keeps smoothing and restore actions in the overflow menu', async () => {
    render(<ActivityActionBar activity={activity()} />, { wrapper })

    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Geschwindigkeit glätten' }))
    fireEvent.click(screen.getByRole('button', { name: 'Anwenden' }))

    await waitFor(() => {
      expect(mockReprocessActivity).toHaveBeenCalledWith('activity-1', ['speed_smooth'], 2)
    })

    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Trackdaten aus Originaldatei wiederherstellen' }))

    await waitFor(() => {
      expect(mockReprocessActivity).toHaveBeenCalledWith('activity-1', ['streams'])
    })
  })

  it('keeps scoped reprocess and sport conflict actions reachable', () => {
    render(<ActivityActionBar activity={{ ...activity(), sport_conflict_pending: true } as Activity} />, { wrapper })

    expect(screen.getByRole('button', { name: /Sportkonflikt/ })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Bereiche neu berechnen...' }))

    expect(screen.getByText('Scope modal')).toBeInTheDocument()
  })

  it('localizes visible action labels in English', async () => {
    await i18n.changeLanguage('en')

    render(<ActivityActionBar activity={{ ...activity(), sport_conflict_pending: true } as Activity} />, { wrapper })

    expect(screen.getByRole('button', { name: /Sport conflict/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Edit' })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
    expect(screen.getByRole('button', { name: 'Smooth speed' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Recompute selected areas...' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Geschwindigkeit glätten' })).not.toBeInTheDocument()
  })

  it('opens the full route draft when routing is available without offline maps', async () => {
    const routeDraft = {
      id: '',
      name: 'Route: Action test',
      sport_type: 'cycling',
      profile: 'trekking',
      waypoints: [
        { id: 'start', latlng: [49, 12], type: 'start' },
        { id: 'end', latlng: [49, 12], type: 'end' },
      ],
      segments: [
        {
          from_waypoint: 'start',
          to_waypoint: 'end',
          mode: 'routed',
          geometry: {
            type: 'LineString',
            coordinates: [
              [12, 49],
              [12.01, 49.01],
              [12, 49],
            ],
          },
          control_points: [],
          smooth: false,
          distance_m: 1234,
          elevation_gain: 56,
          elevation_loss: 34,
        },
      ],
      time_override: false,
      auto_tag: false,
      photos: [],
      tags: [],
      created_at: '2026-05-17T00:00:00Z',
      updated_at: '2026-05-17T00:00:00Z',
    } satisfies PlannedRoute
    mockGetRouteDraftFromActivity.mockResolvedValue(routeDraft)
    function LocationProbe() {
      const location = useLocation()
      return (
        <output aria-label="planner location">
          {JSON.stringify({ pathname: location.pathname, state: location.state })}
        </output>
      )
    }

    render(
      <>
        <ActivityActionBar activity={activity()} />
        <LocationProbe />
      </>,
      { wrapper },
    )
    fireEvent.click(screen.getByRole('button', { name: 'Routenplaner' }))

    await waitFor(() => expect(mockGetRouteDraftFromActivity).toHaveBeenCalledWith('activity-1'))
    await waitFor(() =>
      expect(JSON.parse(screen.getByLabelText('planner location').textContent ?? '')).toEqual({
        pathname: '/map',
        state: { plannerRouteDraft: routeDraft },
      }),
    )
  })

  it.each([
    { hasGPS: false, sport: 'cycling', routing: true },
    { hasGPS: true, sport: 'multisport', routing: true },
    { hasGPS: true, sport: 'cycling', routing: false },
  ])('hides the route planner for $sport with GPS=$hasGPS and routing=$routing', ({ hasGPS, sport, routing }) => {
    capabilities.features.routing.available = routing
    render(<ActivityActionBar activity={{ ...activity(), has_gps: hasGPS, sport_type: sport }} />, { wrapper })
    expect(screen.queryByRole('button', { name: 'Routenplaner' })).not.toBeInTheDocument()
  })

  it.each(['cycling', 'multisport'])('lets the server decide what recomputing everything covers (%s)', async sport => {
    render(<ActivityActionBar activity={{ ...activity(), sport_type: sport } as Activity} />, { wrapper })
    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Alles neu berechnen' }))

    await waitFor(() => expect(mockReprocessActivity).toHaveBeenCalledWith('activity-1'))
  })

  it('names the parts that recomputing everything leaves out', async () => {
    addToast.mockClear()
    mockReprocessActivity.mockResolvedValue({ job_id: 'job-1', skipped_scopes: ['summits', 'surfaces'] })
    render(<ActivityActionBar activity={{ ...activity(), sport_type: 'multisport' } as Activity} />, { wrapper })
    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Alles neu berechnen' }))

    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith({
        type: 'info',
        title: 'Alles neu berechnen',
        message: 'Nicht neu berechnet, weil auf diesem Server nicht verfügbar: Gipfel & Pässe und Untergrundtypen.',
        duration: 15000,
      }),
    )
  })

  it('shows no notice when a multisport activity is recomputed completely', async () => {
    addToast.mockClear()
    render(<ActivityActionBar activity={{ ...activity(), sport_type: 'multisport' } as Activity} />, { wrapper })
    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Alles neu berechnen' }))

    await waitFor(() => expect(mockReprocessActivity).toHaveBeenCalled())
    expect(addToast).not.toHaveBeenCalled()
  })

  it('leaves value-check invalidation to job completion after scoped reprocess acceptance', async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const invalidate = vi.spyOn(qc, 'invalidateQueries')
    const withClient = ({ children }: { children: ReactNode }) => (
      <MemoryRouter>
        <QueryClientProvider client={qc}>{children}</QueryClientProvider>
      </MemoryRouter>
    )
    render(<ActivityActionBar activity={activity()} />, { wrapper: withClient })
    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Bereiche neu berechnen...' }))
    fireEvent.click(screen.getByRole('button', { name: 'Scope modal' }))

    await waitFor(() => expect(qc.getMutationCache().getAll()[0]?.state.status).toBe('success'))
    expect(mockReprocessActivity).toHaveBeenCalledWith('activity-1', ['streams'])
    expect(invalidate).not.toHaveBeenCalled()
  })

  it('reloads stale details on a plain revert conflict', async () => {
    vi.mocked(revertFusion).mockRejectedValueOnce(new ApiError(409, '', { status: 409 }))
    const merged = {
      ...activity(),
      fusion_memberships: [{ field_key: 'distance_m', source_id: 'source-1' }],
    } as Activity
    render(<ActivityActionBar activity={merged} />, { wrapper })
    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    fireEvent.click(screen.getByRole('button', { name: i18n.t('activityActions.revertFusion') }))
    fireEvent.click(screen.getByRole('button', { name: i18n.t('activityActions.revertFusion') }))
    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ title: i18n.t('recordingCards.changed') })),
    )
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(invalidateAfterFusion).toHaveBeenCalledWith(expect.anything(), { regroupedIds: 'all' })
  })

  it('keeps fusion revert and multisport ungroup actions in the overflow menu', () => {
    const fusionActivity = {
      ...activity(),
      fusion_memberships: [{ field_key: 'distance_m', source_id: 'source-1' }],
    } as Activity

    const { rerender } = render(<ActivityActionBar activity={fusionActivity} />, { wrapper })

    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    fireEvent.click(screen.getByRole('button', { name: i18n.t('activityActions.revertFusion') }))
    expect(screen.getByText('Fusion rückgängig machen?')).toBeInTheDocument()
    expect(screen.getByRole('dialog')).toHaveTextContent(
      i18n.t('activityActions.revertFusionWarning', { title: 'Action test' }),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))

    rerender(<ActivityActionBar activity={{ ...activity(), sport_type: 'multisport', has_gps: false } as Activity} />)
    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Gruppe auflösen' }))
    expect(screen.getByText('Gruppe wirklich auflösen?')).toBeInTheDocument()
  })

  it('opens the value corrections dialog from the overflow menu and closes the menu', () => {
    const onOpen = vi.fn()
    render(<ActivityActionBar activity={activity()} onOpenValueSources={onOpen} />, { wrapper })

    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    const entry = screen.getByRole('button', { name: 'Werte korrigieren…' })
    expect(entry).toHaveAttribute('aria-haspopup', 'dialog')
    fireEvent.click(entry)

    expect(onOpen).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('button', { name: 'Werte korrigieren…' })).not.toBeInTheDocument()
  })

  it('lists the value corrections entry with the other corrections, after the track editor', () => {
    render(<ActivityActionBar activity={activity()} onOpenValueSources={vi.fn()} />, { wrapper })
    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    const labels = screen.getAllByRole('button').map(b => b.textContent)
    expect(labels.indexOf('Werte korrigieren…')).toBeGreaterThan(-1)
    expect(labels.indexOf('Werte korrigieren…')).toBeLessThan(labels.indexOf('Geschwindigkeit glätten'))
    expect(screen.getByRole('link', { name: 'Track bearbeiten' })).toBeInTheDocument()
  })

  it('offers the value corrections entry only with a value check, not by sport type', () => {
    const { rerender } = render(<ActivityActionBar activity={activity()} />, { wrapper })
    fireEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen' }))
    // No value check (a multisport parent of any sport type): no entry.
    expect(screen.queryByRole('button', { name: 'Werte korrigieren…' })).not.toBeInTheDocument()

    // The value check decides, not the sport type.
    rerender(
      <ActivityActionBar
        activity={{ ...activity(), sport_type: 'multisport', has_gps: false } as Activity}
        onOpenValueSources={vi.fn()}
      />,
    )
    expect(screen.getByRole('button', { name: 'Werte korrigieren…' })).toBeInTheDocument()
  })
})
