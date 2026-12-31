import '@testing-library/jest-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Segment } from '@/api/segments'
import { i18n } from '@/i18n/i18n'
import { SegmentHeader, type SegmentHeaderProps } from './SegmentHeader'

const mocks = vi.hoisted(() => ({
  roomy: true,
  recompute: true,
  jobs: [] as object[],
  start: vi.fn(),
  exportSegment: vi.fn(),
  openModal: vi.fn(),
  api: vi.fn(),
  viewer: { user_id: 'owner', is_admin: false } as { user_id: string; is_admin: boolean } | null,
}))

vi.mock('@/hooks/useMediaQuery', () => ({ useMediaQuery: () => mocks.roomy }))
vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({
    data: {
      features: {
        segment_recompute: { configured: mocks.recompute, available: mocks.recompute },
        segment_publish: { configured: true, available: true },
      },
    },
  }),
}))
vi.mock('@/lib/useActiveJobs', () => ({ useActiveJobs: () => ({ jobs: mocks.jobs }) }))
vi.mock('@/lib/modal', () => ({ useModal: () => ({ openModal: mocks.openModal }) }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))
vi.mock('@/api/auth', () => ({ getMe: () => Promise.resolve(mocks.viewer) }))
vi.mock('@/api/client', async original => ({ ...(await original<object>()), apiClient: mocks.api }))
vi.mock('@/lib/utils', async original => ({ ...(await original<object>()), triggerBlobDownload: vi.fn() }))
vi.mock('@/api/segments', async original => ({
  ...(await original<object>()),
  recomputeSegment: mocks.start,
  exportSegment: mocks.exportSegment,
}))

function renderHeader(segment: Partial<Segment> = {}, props: Partial<SegmentHeaderProps> = {}) {
  const handlers = { onEdit: vi.fn(), onEditCourse: vi.fn() }
  render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <SegmentHeader
          segment={
            {
              id: 'seg-1',
              name: 'Testanstieg',
              sport_group: 'bike',
              segment_type: 'standard',
              effort_count: 214,
              athlete_count: 31,
              ridden_count: 38,
              visibility: 'private',
              created_by: 'owner',
              course_editable: true,
              track_geojson: '{}',
              ...segment,
            } as Segment
          }
          viewer={mocks.viewer}
          {...handlers}
          {...props}
        />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  return handlers
}

const open = (name: string) => fireEvent.keyDown(screen.getByRole('button', { name }), { key: 'Enter' })
const entries = () => screen.getAllByRole('menuitem').map(item => item.textContent)
const buttons = () => screen.getAllByRole('button').map(button => button.textContent || button.ariaLabel)

describe('SegmentHeader', () => {
  beforeEach(() => {
    Object.assign(mocks, {
      roomy: true,
      recompute: true,
      jobs: [],
      viewer: { user_id: 'owner', is_admin: false },
    })
    mocks.openModal.mockReset()
    mocks.start.mockReset().mockResolvedValue({ run_id: 'run' })
    mocks.exportSegment.mockReset().mockResolvedValue({ blob: new Blob() })
    mocks.api.mockReset().mockResolvedValue({ favorite: true })
  })
  afterEach(async () => {
    cleanup()
    await i18n.changeLanguage('de')
  })

  it('puts everything the owner may do into two menus, deleting set apart at the end', async () => {
    renderHeader()
    expect(buttons()).toEqual(['Favorit', 'Auf Karte', 'Bearbeiten', 'Exportieren'])
    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Favorit' })).toHaveAttribute('aria-pressed', 'true')
    })
    open('Bearbeiten')
    expect(entries()).toEqual(['Angaben ändern', 'Strecke ändern', 'Neu berechnen', 'Veröffentlichen', 'Löschen'])
    expect(screen.getByRole('separator').nextElementSibling).toHaveTextContent('Löschen')
  })

  it('runs a choice once the menu is closed and the focus is back on its button', async () => {
    let focused: Element | null = null
    const onEdit = vi.fn(() => queueMicrotask(() => (focused = document.activeElement)))
    renderHeader({}, { onEdit })
    open('Bearbeiten')
    fireEvent.click(screen.getByRole('menuitem', { name: 'Angaben ändern' }))
    await waitFor(() => expect(onEdit).toHaveBeenCalledExactlyOnceWith('all'))
    expect(screen.queryByRole('menu')).toBeNull()
    expect(focused).toBe(screen.getByRole('button', { name: 'Bearbeiten' }))
  })

  it('exports both formats and asks before deleting', async () => {
    renderHeader()
    open('Exportieren')
    expect(entries()).toEqual(['GPX exportieren', 'GeoJSON exportieren'])
    fireEvent.click(screen.getByRole('menuitem', { name: 'GeoJSON exportieren' }))
    await waitFor(() => expect(mocks.exportSegment).toHaveBeenCalledExactlyOnceWith('seg-1', 'geojson'))
    open('Bearbeiten')
    fireEvent.click(screen.getByRole('menuitem', { name: 'Löschen' }))
    await waitFor(() => expect(mocks.openModal).toHaveBeenCalledOnce())
  })

  it('shows a single entry as its own button and no empty menu', async () => {
    mocks.viewer = { user_id: 'other', is_admin: false }
    renderHeader({ visibility: 'public', track_geojson: undefined })
    expect(buttons()).toEqual(['Favorit', 'Auf Karte', 'Neu berechnen'])
    fireEvent.click(screen.getByRole('button', { name: 'Neu berechnen' }))
    await waitFor(() => expect(mocks.start).toHaveBeenCalled())
  })

  it('offers no edit menu to a visitor without any right', () => {
    mocks.viewer = { user_id: 'other', is_admin: false }
    mocks.recompute = false
    renderHeader({ visibility: 'public' })
    expect(buttons()).toEqual(['Favorit', 'Auf Karte', 'Exportieren'])
  })

  it('keeps a running recalculation visible next to a usable menu', () => {
    mocks.jobs = [{ user_id: 'owner', entity_id: 'seg-1', status: 'running', job_type: 'segment_recompute' }]
    renderHeader()
    expect(screen.getByRole('status')).toHaveTextContent('Wird neu berechnet')
    open('Bearbeiten')
    expect(screen.getByRole('menuitem', { name: 'Wird neu berechnet' })).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByRole('menuitem', { name: 'Angaben ändern' })).not.toHaveAttribute('aria-disabled')
  })

  it('has the favorite and one menu with everything else on a phone', async () => {
    mocks.roomy = false
    mocks.jobs = [{ user_id: 'owner', entity_id: 'seg-1', status: 'running', job_type: 'segment_recompute' }]
    renderHeader()
    await screen.findByRole('button', { name: 'Favorit', pressed: true })
    expect(buttons()).toEqual(['Favorit', 'Weitere Aktionen'])
    expect(screen.getByRole('status')).toHaveTextContent('Wird neu berechnet')
    open('Weitere Aktionen')
    expect(entries()).toEqual([
      'Auf Karte',
      'Angaben ändern',
      'Strecke ändern',
      'Wird neu berechnet',
      'Veröffentlichen',
      'GPX exportieren',
      'GeoJSON exportieren',
      'Löschen',
    ])
  })

  it('names times and people separately and leaves out missing people', () => {
    renderHeader({}, { standing: <div>Eigene Zahlen</div> })
    const header = within(screen.getByRole('banner'))
    expect(header.getByText('214 Zeiten')).toBeInTheDocument()
    expect(header.getByText('31 Personen')).toBeInTheDocument()
    expect(header.getByText('Eigene Zahlen')).toBeInTheDocument()
    expect(header.queryByText(/38/)).toBeNull()
  })

  it('counts a private segment without people', () => {
    renderHeader({ effort_count: 1, athlete_count: 0 })
    expect(screen.getByText('1 Zeit')).toBeInTheDocument()
    expect(screen.queryByText(/Person/)).toBeNull()
  })

  it.each([
    ['en', '214 times', '31 people', 'Favorite'],
    ['fr', '214 temps', '31 personnes', 'Favori'],
    ['it', '214 tempi', '31 persone', 'Preferito'],
    ['es', '214 tiempos', '31 personas', 'Favorito'],
  ])('is translated: %s', async (language, times, people, favorite) => {
    await i18n.changeLanguage(language)
    renderHeader()
    expect(screen.getByText(times)).toBeInTheDocument()
    expect(screen.getByText(people)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: favorite })).toBeInTheDocument()
  })
})
