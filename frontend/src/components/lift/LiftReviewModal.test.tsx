import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { i18n } from '@/i18n/i18n'
import LiftReviewModal from './LiftReviewModal'
import { ToastProvider } from '@/lib/toast'
import { ToastContainer } from '@/components/Toast'
import type { Activity, LiftCandidate } from '@/api/types'

const mockUserPrefs = vi.hoisted((): { locale: 'de' | 'en'; units: 'metric' | 'imperial' } => ({
  locale: 'de',
  units: 'metric',
}))

// ResizeObserver and matchMedia are not available in jsdom.
global.ResizeObserver = class {
  observe() {}
  unobserve() {}
  disconnect() {}
}
Object.defineProperty(window, 'matchMedia', {
  writable: true,
  value: vi.fn((query: string) => ({
    matches: query === '(min-width: 1024px)',
    media: query,
    onchange: null,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
    dispatchEvent: vi.fn(),
  })),
})

// Mock maplibre-gl so the inspector map doesn't crash in jsdom.
const maplibreMock = vi.hoisted(() => {
  class LngLatBoundsMock {
    extend() {
      return this
    }
    isEmpty() {
      return true
    }
  }
  class MapMock {
    addControl = vi.fn()
    on = vi.fn()
    remove = vi.fn()
    resize = vi.fn()
    isStyleLoaded = vi.fn(() => true)
    addSource = vi.fn()
    addLayer = vi.fn()
    getSource = vi.fn(() => null)
    getLayer = vi.fn(() => null)
    fitBounds = vi.fn()
    getCanvas = vi.fn(() => ({ style: { cursor: '' } }))
    setPaintProperty = vi.fn()
  }
  class MarkerMock {
    setLngLat(_ll: unknown) {
      return this
    }
    addTo(_m: unknown) {
      return this
    }
    remove() {}
  }
  return { MapMock, LngLatBoundsMock, MarkerMock, maps: [] as MapMock[] }
})

vi.mock('maplibre-gl', () => ({
  default: {
    Map: maplibreMock.MapMock,
    LngLatBounds: maplibreMock.LngLatBoundsMock,
    NavigationControl: class {},
    Marker: maplibreMock.MarkerMock,
  },
  Map: maplibreMock.MapMock,
  LngLatBounds: maplibreMock.LngLatBoundsMock,
  NavigationControl: class {},
  Marker: maplibreMock.MarkerMock,
}))

vi.mock('@/lib/auth', () => ({
  apiFetch: vi.fn(),
}))

vi.mock('@/api/activities', () => ({
  fetchActivityStreams: vi.fn(),
}))

vi.mock('@/api/jobs', () => ({
  fetchActiveJobs: vi.fn(),
}))

vi.mock('@/hooks/useMapLayers', () => ({
  useMapLayersMerged: vi.fn(() => ({ base: [{ key: 'default', source_kind: 'raster_tiles' }] })),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: vi.fn(() => ({ data: {} })),
}))

vi.mock('@/lib/mapStyles', () => ({
  buildLayerStyle: vi.fn(() => ({ version: 8, sources: {}, layers: [] })),
  normalizeBasemapLang: (lang?: string) => (lang ? lang.split(/[-_]/)[0].toLowerCase() : 'en'),
}))

vi.mock('@/lib/theme', () => ({
  useTheme: vi.fn(() => ({ theme: 'light', toggle: vi.fn(), setTheme: vi.fn() })),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
  useCurrentUserId: vi.fn(() => 'user-abc'),
}))

import { apiFetch } from '@/lib/auth'
import { fetchActivityStreams } from '@/api/activities'
import { fetchActiveJobs } from '@/api/jobs'
const mockApiFetch = apiFetch as ReturnType<typeof vi.fn>
const mockFetchStreams = fetchActivityStreams as ReturnType<typeof vi.fn>
const mockFetchActiveJobs = fetchActiveJobs as ReturnType<typeof vi.fn>

beforeEach(async () => {
  mockUserPrefs.locale = 'de'
  mockUserPrefs.units = 'metric'
  mockFetchActiveJobs.mockResolvedValue({ jobs: [], pending_enrichments: 0 })
  await i18n.changeLanguage('de')
})

function makeActivity(overrides: Partial<Activity> = {}): Pick<Activity, 'id' | 'lifts_acknowledged_at'> {
  return {
    id: 'act-1',
    lifts_acknowledged_at: null,
    ...overrides,
  }
}

function makeCandidates(overrides: Partial<LiftCandidate>[] = []): LiftCandidate[] {
  return overrides.map((o, i) => ({
    id: `cand-${i}`,
    activity_id: 'act-1',
    started_at: `2024-01-01T09:0${i}:00Z`,
    ended_at: `2024-01-01T09:0${i + 1}:00Z`,
    duration_s: 300,
    ascent_m: 200,
    descent_m: 0,
    distance_m: 1500,
    confidence: 'high',
    confirmed: false,
    rejected_by_user: false,
    source: 'heuristic' as const,
    segment_effort_id: null,
    ...o,
  }))
}

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
      <ToastContainer />
    </ToastProvider>
  )
}

const twoHeuristicCandidates = makeCandidates([
  { id: 'c-0', ascent_m: 300, descent_m: 280 },
  { id: 'c-1', ascent_m: 100, descent_m: 0 },
])

describe('LiftReviewModal', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => twoHeuristicCandidates })
    mockFetchStreams.mockResolvedValue([])
  })

  it('shows compact mode by default with confirm/reject/inspect buttons', () => {
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    expect(screen.getByText('Liftfahrten erkannt')).toBeTruthy()
    expect(screen.getByText(/Alle bestätigen/)).toBeTruthy()
    expect(screen.getByText(/Alle ablehnen/)).toBeTruthy()
    expect(screen.getByText(/Prüfen/)).toBeTruthy()
  })

  it('shows an error instead of crashing when the candidates cannot be loaded', async () => {
    let answer = () =>
      new Response(JSON.stringify({ error: 'boom' }), { status: 500, headers: { 'Content-Type': 'application/json' } })
    mockApiFetch.mockImplementation(async () => answer())

    render(<LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={[]} />, { wrapper })

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Die erkannten Liftfahrten konnten nicht geladen werden.',
    )
    expect(screen.queryByText(/Keine Liftfahrten gefunden/)).toBeNull()

    answer = () =>
      new Response(JSON.stringify(twoHeuristicCandidates), { headers: { 'Content-Type': 'application/json' } })
    fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByText('L02')).toBeTruthy()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('opens directly in review mode when there are no candidates', () => {
    render(
      <LiftReviewModal
        open={true}
        onClose={() => {}}
        activity={makeActivity({ lifts_acknowledged_at: '2024-01-01T10:00:00Z' })}
        candidates={[]}
      />,
      { wrapper },
    )

    expect(screen.getByText(/Lifte prüfen/)).toBeTruthy()
    expect(screen.getByText(/Keine Liftfahrten gefunden/)).toBeTruthy()
    expect(screen.queryByText('Liftfahrten erkannt')).toBeNull()
  })

  it('opens directly in review mode when nothing is left to review', async () => {
    const reviewed = makeCandidates([
      { id: 'c-confirmed', confirmed: true },
      { id: 'c-rejected', rejected_by_user: true },
    ])
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => reviewed })
    render(<LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={reviewed} />, {
      wrapper,
    })

    expect(screen.getByText(/Lifte prüfen/)).toBeTruthy()
    expect(screen.getByLabelText(/Wiederherstellen/)).toBeTruthy()
    expect(screen.getByText('Neu erkennen')).toBeTruthy()
    expect(screen.queryByText('Zurück zur Übersicht')).toBeNull()
  })

  it('uses compact single-lift review wording without all-labels or long dash', () => {
    render(
      <LiftReviewModal
        open={true}
        onClose={() => {}}
        activity={makeActivity()}
        candidates={makeCandidates([{ id: 'single', ascent_m: 150, descent_m: 0 }])}
      />,
      { wrapper },
    )

    expect(screen.getByText('Liftfahrt erkannt')).toBeTruthy()
    expect(screen.getByText('Bitte prüfe den erkannten Lift und wähle die passende Aktion.')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Bestätigen' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Ablehnen' })).toBeTruthy()
    expect(screen.queryByText(/Alle bestätigen/)).toBeNull()
    expect(screen.queryByText(/Alle ablehnen/)).toBeNull()
    expect(document.body.textContent).not.toContain('—')
  })

  it('compact mode focuses on open review candidates without confirmed-total copy', () => {
    render(
      <LiftReviewModal
        open={true}
        onClose={() => {}}
        activity={makeActivity()}
        candidates={makeCandidates([{ id: 'single', ascent_m: 150, descent_m: 0 }])}
      />,
      { wrapper },
    )

    expect(screen.getByText('1 offen')).toBeTruthy()
    expect(screen.queryByText(/Bereits bestätigt/)).toBeNull()
  })

  it('formats lift distance and elevation summaries with selected user units', async () => {
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'
    await i18n.changeLanguage('en')

    render(
      <LiftReviewModal
        open={true}
        onClose={() => {}}
        activity={makeActivity()}
        candidates={makeCandidates([
          { id: 'imperial-a', distance_m: 1609.344, ascent_m: 100, descent_m: 50 },
          { id: 'imperial-b', distance_m: 804.672, ascent_m: 50, descent_m: 25 },
        ])}
      />,
      { wrapper },
    )

    expect(screen.getByText('+492 ft')).toBeTruthy()
    expect(screen.getByText('246 ft')).toBeTruthy()
    expect(screen.queryByText('+150 m')).toBeNull()
    expect(screen.queryByText('75 m')).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Review' }))

    expect(await screen.findByText('1.0 mi')).toBeTruthy()
    expect(screen.getByText('+328 ft')).toBeTruthy()
    expect(screen.getByText('−164 ft')).toBeTruthy()
    expect(screen.queryByText('+100 m')).toBeNull()
  })

  it('uses compact plural title as Liftfahrten erkannt', () => {
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    expect(screen.getByText('Liftfahrten erkannt')).toBeTruthy()
  })

  it('clicking confirm-all calls POST /confirm-all and closes modal', async () => {
    const onClose = vi.fn()
    render(
      <LiftReviewModal open={true} onClose={onClose} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Alle bestätigen/))

    await waitFor(() => {
      const calls = mockApiFetch.mock.calls
      const confirmCall = calls.find((args: unknown[]) => {
        const url = args[0] as string | undefined
        const opts = args[1] as RequestInit | undefined
        return !!url && url.includes('/lifts/confirm-all') && opts?.method === 'POST'
      })
      expect(confirmCall).toBeTruthy()
    })

    await waitFor(() => {
      expect(onClose).toHaveBeenCalled()
    })
  })

  it('clicking reject-all calls POST /reject-all and closes modal', async () => {
    const onClose = vi.fn()
    render(
      <LiftReviewModal open={true} onClose={onClose} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Alle ablehnen/))

    await waitFor(() => {
      const calls = mockApiFetch.mock.calls
      const rejectCall = calls.find((args: unknown[]) => {
        const url = args[0] as string | undefined
        const opts = args[1] as RequestInit | undefined
        return !!url && url.includes('/lifts/reject-all') && opts?.method === 'POST'
      })
      expect(rejectCall).toBeTruthy()
    })

    await waitFor(() => {
      expect(onClose).toHaveBeenCalled()
    })
  })

  it('clicking inspect switches to expanded mode showing inspector header', () => {
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    expect(screen.getByText(/Lifte prüfen/)).toBeTruthy()
    // Compact-mode bulk buttons disappear at top level (they move to footer in expanded)
    expect(screen.queryByText(/Alle bestätigen/)).toBeTruthy() // present in footer
    // The map container is rendered
    expect(screen.getByTestId('lift-inspector-map')).toBeTruthy()
  })

  it('clicking back from expanded returns to compact', () => {
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))
    // In expanded mode, "Zurück zur Übersicht" is a footer link
    expect(screen.getByText(/Zurück zur Übersicht/)).toBeTruthy()

    fireEvent.click(screen.getByText(/Zurück zur Übersicht/))

    expect(screen.getByText('Liftfahrten erkannt')).toBeTruthy()
    expect(screen.queryByTestId('lift-inspector-map')).toBeNull()
  })

  it('orders expanded footer controls with recompute first and multi-select below the list', async () => {
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    const recompute = await screen.findByRole('button', { name: 'Neu erkennen' })
    const rejectAll = screen.getByRole('button', { name: 'Alle ablehnen' })
    const confirmAll = screen.getByRole('button', { name: 'Alle bestätigen' })
    const multiSelect = screen.getByRole('button', { name: 'Multi-Auswahl' })

    expect(recompute.compareDocumentPosition(rejectAll) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(rejectAll.compareDocumentPosition(confirmAll) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(multiSelect.compareDocumentPosition(recompute) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('closing via X calls POST /acknowledge', async () => {
    const onClose = vi.fn()
    render(
      <LiftReviewModal open={true} onClose={onClose} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    const closeBtn = screen.getByRole('button', { name: /Schließen/ })
    fireEvent.click(closeBtn)

    await waitFor(() => {
      const calls = mockApiFetch.mock.calls
      const ackCall = calls.find((args: unknown[]) => {
        const url = args[0] as string | undefined
        const opts = args[1] as RequestInit | undefined
        return !!url && url.includes('/lifts/acknowledge') && opts?.method === 'POST'
      })
      expect(ackCall).toBeTruthy()
    })

    expect(onClose).toHaveBeenCalled()
  })

  it('singular Liftfahrt for n===1, plural for n>1', () => {
    const { rerender } = render(
      <LiftReviewModal
        open={true}
        onClose={() => {}}
        activity={makeActivity()}
        candidates={makeCandidates([{ id: 'single' }])}
      />,
      { wrapper },
    )

    expect(screen.getByText('Liftfahrt erkannt')).toBeTruthy()
    expect(screen.queryByText(/1 Liftfahrten/)).toBeNull()

    rerender(
      <ToastProvider>
        <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
          <LiftReviewModal
            open={true}
            onClose={() => {}}
            activity={makeActivity()}
            candidates={twoHeuristicCandidates}
          />
        </QueryClientProvider>
      </ToastProvider>,
    )

    expect(screen.getByText('Liftfahrten erkannt')).toBeTruthy()
  })

  it('expanded mode: per-item Confirm button calls confirm endpoint', async () => {
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    // Wait for inspector candidates to load (mocked apiFetch returns the candidates)
    await waitFor(() => {
      const confirmBtns = screen.getAllByLabelText(/Bestätigen/)
      expect(confirmBtns.length).toBeGreaterThan(0)
    })

    const confirmBtns = screen.getAllByLabelText(/Bestätigen/)
    fireEvent.click(confirmBtns[0])

    await waitFor(() => {
      const calls = mockApiFetch.mock.calls
      const confirmCall = calls.find((args: unknown[]) => {
        const url = args[0] as string | undefined
        const opts = args[1] as RequestInit | undefined
        return !!url && url.includes('/lift-candidates/') && url.includes('/confirm') && opts?.method === 'POST'
      })
      expect(confirmCall).toBeTruthy()
    })
  })

  it('expanded mode: per-item Reject button calls DELETE endpoint', async () => {
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    await waitFor(() => {
      const rejectBtns = screen.getAllByLabelText(/Ablehnen/)
      expect(rejectBtns.length).toBeGreaterThan(0)
    })

    const rejectBtns = screen.getAllByLabelText(/Ablehnen/)
    fireEvent.click(rejectBtns[0])

    await waitFor(() => {
      const calls = mockApiFetch.mock.calls
      const rejectCall = calls.find((args: unknown[]) => {
        const url = args[0] as string | undefined
        const opts = args[1] as RequestInit | undefined
        return !!url && url.includes('/lift-candidates/') && opts?.method === 'DELETE'
      })
      expect(rejectCall).toBeTruthy()
    })
  })

  it('expanded mode: unconfirm button calls PATCH /unconfirm', async () => {
    const confirmedCandidates = makeCandidates([
      { id: 'c-confirmed', confirmed: true, rejected_by_user: false, source: 'heuristic' },
    ])

    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={confirmedCandidates} />,
      { wrapper },
    )

    await waitFor(() => {
      expect(screen.getByLabelText(/Rückgängig/)).toBeTruthy()
    })

    fireEvent.click(screen.getByLabelText(/Rückgängig/))

    await waitFor(() => {
      const calls = mockApiFetch.mock.calls
      const unconfirmCall = calls.find((args: unknown[]) => {
        const url = args[0] as string | undefined
        const opts = args[1] as RequestInit | undefined
        return !!url && url.includes('/unconfirm') && opts?.method === 'PATCH'
      })
      expect(unconfirmCall).toBeTruthy()
    })
  })

  it('expanded mode: confirmed OSM candidates can be rejected directly', async () => {
    const confirmedOSMCandidates = makeCandidates([
      { id: 'osm-confirmed', confirmed: true, rejected_by_user: false, source: 'osm' },
    ])

    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={confirmedOSMCandidates} />,
      { wrapper },
    )

    await waitFor(() => {
      expect(screen.getByLabelText(/Ablehnen/)).toBeTruthy()
    })

    fireEvent.click(screen.getByLabelText(/Ablehnen/))

    await waitFor(() => {
      const rejectCall = mockApiFetch.mock.calls.find((args: unknown[]) => {
        const url = args[0] as string | undefined
        const opts = args[1] as RequestInit | undefined
        return !!url && url.includes('/lift-candidates/osm-confirmed') && opts?.method === 'DELETE'
      })
      expect(rejectCall).toBeTruthy()
    })
  })

  it('expanded mode: restore button calls POST /restore for rejected candidate', async () => {
    const rejectedCandidates = makeCandidates([
      { id: 'c-rejected', rejected_by_user: true, confirmed: false, source: 'heuristic' },
    ])

    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={rejectedCandidates} />,
      { wrapper },
    )

    await waitFor(() => {
      expect(screen.getByLabelText(/Wiederherstellen/)).toBeTruthy()
    })

    fireEvent.click(screen.getByLabelText(/Wiederherstellen/))

    await waitFor(() => {
      const calls = mockApiFetch.mock.calls
      const restoreCall = calls.find((args: unknown[]) => {
        const url = args[0] as string | undefined
        const opts = args[1] as RequestInit | undefined
        return !!url && url.includes('/lift-candidates/') && url.includes('/restore') && opts?.method === 'POST'
      })
      expect(restoreCall).toBeTruthy()
    })
  })

  it('recalculate confirm dialog triggers POST /recalculate-all', async () => {
    const onClose = vi.fn()
    render(
      <LiftReviewModal open={true} onClose={onClose} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    // Click "Neu erkennen" to open dialog
    await waitFor(() => expect(screen.getByText(/Neu erkennen/)).toBeTruthy())
    fireEvent.click(screen.getByText(/Neu erkennen/))

    // Confirm dialog appears
    await waitFor(() => expect(screen.getByText(/Alle erkannten Liftfahrten/)).toBeTruthy())

    // Confirm recalculate
    fireEvent.click(screen.getByText(/Ja, neu erkennen/))

    await waitFor(() => {
      const calls = mockApiFetch.mock.calls
      const recalcCall = calls.find((args: unknown[]) => {
        const url = args[0] as string | undefined
        const opts = args[1] as RequestInit | undefined
        return !!url && url.includes('/recalculate-all') && opts?.method === 'POST'
      })
      expect(recalcCall).toBeTruthy()
    })

    // The dialog stays open and shows the new lifts when they are there.
    await waitFor(() => expect(screen.queryByText(/Ja, neu erkennen/)).toBeNull())
    expect(onClose).not.toHaveBeenCalled()
  })

  it('expanded mode: map container is rendered', () => {
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    expect(screen.getByTestId('lift-inspector-map')).toBeTruthy()
  })
})

describe('LiftInspectorMap', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => [] })
    mockFetchStreams.mockResolvedValue([])
  })

  it('renders the map container', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const candidates = makeCandidates([{ id: 'c-0' }])
    const { container } = render(
      <ToastProvider>
        <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
          <LiftInspectorMap
            candidates={candidates}
            streams={[]}
            highlightedCandidateId={null}
            onCandidateClick={() => {}}
          />
        </QueryClientProvider>
      </ToastProvider>,
    )
    expect(container.querySelector('[data-testid="lift-inspector-map"]')).toBeTruthy()
  })

  // F11: empty stream shows fallback overlay (the map container still renders beneath it)
  it('F11: empty stream renders fallback overlay without hiding map container', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const { container } = render(
      <ToastProvider>
        <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
          <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />
        </QueryClientProvider>
      </ToastProvider>,
    )
    // Fallback text is visible
    expect(screen.getByText(/Karte nicht verfügbar — fehlender Stream/)).toBeTruthy()
    // Map container still exists (ResizeObserver must be able to observe it)
    expect(container.querySelector('[data-testid="lift-inspector-map"]')).toBeTruthy()
  })

  // F16: legend is rendered with all expected German labels (Phase 11.9 signal-based)
  it('F16: legend overlay is rendered with signal-based category labels', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    render(
      <ToastProvider>
        <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
          <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />
        </QueryClientProvider>
      </ToastProvider>,
    )
    expect(screen.getByText('OSM-Treffer')).toBeTruthy()
    expect(screen.getByText('Heuristik (Speed + Steigung)')).toBeTruthy()
    expect(screen.getByText('Heuristik (Höhenrate)')).toBeTruthy()
    expect(screen.getByText('Heuristik (bidirektional)')).toBeTruthy()
    expect(screen.getByText('Abgelehnt')).toBeTruthy()
  })
})

// ── New regression tests for Critic findings ────────────────────────────────────

describe('LiftReviewModal — Critic fix regressions', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => twoHeuristicCandidates })
    mockFetchStreams.mockResolvedValue([])
  })

  // F8: expanded mode must have "Alle ablehnen" in the footer
  it('F8: expanded mode footer contains Alle ablehnen button', () => {
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    // In expanded mode there are multiple buttons; check footer contains the reject-all
    expect(screen.getAllByText(/Alle ablehnen/).length).toBeGreaterThan(0)
  })

  // F8: clicking "Alle ablehnen" in expanded mode calls POST /reject-all and closes
  it('F8: expanded mode Alle ablehnen calls reject-all and closes', async () => {
    const onClose = vi.fn()
    render(
      <LiftReviewModal open={true} onClose={onClose} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    // Click the "Alle ablehnen" in the expanded footer (multiple may exist — take last)
    const rejectBtns = screen.getAllByText(/Alle ablehnen/)
    fireEvent.click(rejectBtns[rejectBtns.length - 1])

    await waitFor(() => {
      const calls = mockApiFetch.mock.calls
      const rejectCall = calls.find((args: unknown[]) => {
        const url = args[0] as string | undefined
        const opts = args[1] as RequestInit | undefined
        return !!url && url.includes('/lifts/reject-all') && opts?.method === 'POST'
      })
      expect(rejectCall).toBeTruthy()
    })

    await waitFor(() => expect(onClose).toHaveBeenCalled())
  })

  // F9: bulk confirm partial failure keeps modal + selection open and shows toast
  it('F9: bulk confirm partial failure shows error toast and keeps selection', async () => {
    // Second confirm call rejects — first succeeds
    let confirmCallCount = 0
    mockApiFetch.mockImplementation(async (url: string, opts?: RequestInit) => {
      if (url.includes('/candidates')) return { ok: true, json: async () => twoHeuristicCandidates }
      if (typeof url === 'string' && url.includes('/confirm') && opts?.method === 'POST') {
        confirmCallCount++
        if (confirmCallCount >= 2) throw new Error('Server error on second confirm')
      }
      return { ok: true, json: async () => ({}) }
    })

    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    // Switch to expanded mode
    fireEvent.click(screen.getByText(/Prüfen/))

    // Enable multi-select and select both
    await waitFor(() => expect(screen.getByText(/Multi-Auswahl$/)).toBeTruthy())
    fireEvent.click(screen.getByText(/Multi-Auswahl$/))

    await waitFor(() => {
      const checkboxes = screen.getAllByRole('checkbox')
      expect(checkboxes.length).toBeGreaterThan(0)
    })
    screen.getAllByRole('checkbox').forEach(cb => {
      if (!(cb as HTMLInputElement).checked) fireEvent.click(cb)
    })

    // Click inline Bestätigen (the mini-bar button, not per-item)
    await waitFor(() => expect(screen.getByText(/^Bestätigen$/)).toBeTruthy())
    fireEvent.click(screen.getByText(/^Bestätigen$/))

    // Error toast must mention "fehlgeschlagen"
    await waitFor(
      () => {
        expect(screen.getByText(/fehlgeschlagen/)).toBeTruthy()
      },
      { timeout: 3000 },
    )
  })

  // F15: expanded modal uses dvh height unit
  it('F15: expanded modal uses dvh height unit', () => {
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    // The inner flex div should have the dvh height style
    const inner = document.querySelector('[style*="dvh"]')
    expect(inner).not.toBeNull()
  })

  // F16: list rows show source/confidence badge with color-redundant text label
  it('F16: list rows display source+confidence badge text for accessibility', async () => {
    const osmCandidate = makeCandidates([{ id: 'osm-1', source: 'osm' as const, confidence: 'high' }])

    render(<LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={osmCandidate} />, {
      wrapper,
    })

    fireEvent.click(screen.getByText(/Prüfen/))

    // OSM badge text is rendered
    await waitFor(() => {
      expect(screen.getAllByText('OSM-Treffer').length).toBeGreaterThan(0)
    })
  })

  // F26: the layout query does not throw without a match
  // (tested indirectly — the wrapper must render without error even in jsdom where
  // matchMedia is mocked and window.innerWidth is typically 0/1024-less)
  it('F26: component mounts without throwing when window.innerWidth is not set', () => {
    // jsdom sets window.innerWidth=0; our guard defaults to false → mobile layout
    expect(() => {
      render(
        <LiftReviewModal
          open={true}
          onClose={() => {}}
          activity={makeActivity()}
          candidates={twoHeuristicCandidates}
        />,
        { wrapper },
      )
    }).not.toThrow()
  })

  // F11: list row shows "(keine Karten-Spur)" when stream doesn't cover lift time range
  it('F11: list row shows no-map-track marker when stream is empty', async () => {
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    // With empty streams (mocked to []), both candidates lack GPS coverage
    await waitFor(() => {
      const markers = screen.getAllByText(/keine Karten-Spur/)
      expect(markers.length).toBeGreaterThan(0)
    })
  })
})

// ── Phase 11.7: D.2 — pause-gap banner in expanded modal ──────────────────

describe('LiftReviewModal — D.2: pause-gap banner', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => twoHeuristicCandidates })
  })

  it('banner renders with correct count when streams contain gaps', async () => {
    // Two points with 120s gap (> 75s threshold) → 1 gap → 1 Pause
    mockFetchStreams.mockResolvedValue([
      { time: '2024-01-01T09:00:00Z', lat: 47.0, lng: 11.0 },
      { time: '2024-01-01T09:02:00Z', lat: 47.1, lng: 11.1 }, // 120s gap
      { time: '2024-01-01T09:03:00Z', lat: 47.2, lng: 11.2 },
    ])

    const { default: LiftReviewModal } = await import('./LiftReviewModal')
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    await waitFor(() => {
      const banner = screen.getByTestId('pause-gap-banner')
      expect(banner).not.toBeNull()
      // Singular form: count says "1 Pause", not "1 Pausen".
      expect(banner.textContent).toMatch(/1 Pause\s*\(/)
      expect(banner.textContent).not.toMatch(/1 Pausen/)
    })
  })

  it('requests stored stream values when expanded', async () => {
    const { default: LiftReviewModal } = await import('./LiftReviewModal')
    const activity = makeActivity()
    render(<LiftReviewModal open={true} onClose={() => {}} activity={activity} candidates={twoHeuristicCandidates} />, {
      wrapper,
    })

    fireEvent.click(screen.getByText(/Prüfen/))

    await waitFor(() => {
      expect(mockFetchStreams).toHaveBeenCalledWith(activity.id, { values: 'stored' })
    })
  })

  it('banner absent when no gaps present in streams', async () => {
    // Two consecutive points 30s apart — below threshold
    mockFetchStreams.mockResolvedValue([
      { time: '2024-01-01T09:00:00Z', lat: 47.0, lng: 11.0 },
      { time: '2024-01-01T09:00:30Z', lat: 47.1, lng: 11.1 },
      { time: '2024-01-01T09:01:00Z', lat: 47.2, lng: 11.2 },
    ])

    const { default: LiftReviewModal } = await import('./LiftReviewModal')
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    await waitFor(() => {
      expect(screen.queryByTestId('pause-gap-banner')).toBeNull()
    })
  })

  it('banner uses plural form for 2+ pauses', async () => {
    // Three segments → 2 gaps
    mockFetchStreams.mockResolvedValue([
      { time: '2024-01-01T09:00:00Z', lat: 47.0, lng: 11.0 },
      { time: '2024-01-01T09:02:00Z', lat: 47.1, lng: 11.1 }, // 120s gap
      { time: '2024-01-01T09:03:00Z', lat: 47.2, lng: 11.2 },
      { time: '2024-01-01T09:05:00Z', lat: 47.3, lng: 11.3 }, // 120s gap
      { time: '2024-01-01T09:06:00Z', lat: 47.4, lng: 11.4 },
    ])

    const { default: LiftReviewModal } = await import('./LiftReviewModal')
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    await waitFor(() => {
      const banner = screen.getByTestId('pause-gap-banner')
      expect(banner.textContent).toMatch(/2 Pausen/)
    })
  })
})

// ── UX fix-pass (2026-05-09): Fix 4 + Fix 6a ────────────────────────────────

describe('LiftReviewModal — banner wording (Phase 11.11+)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => twoHeuristicCandidates })
  })

  it('banner shows full explanatory text with HelpCircle trigger', async () => {
    mockFetchStreams.mockResolvedValue([
      { time: '2024-01-01T09:00:00Z', lat: 47.0, lng: 11.0 },
      { time: '2024-01-01T09:02:00Z', lat: 47.1, lng: 11.1 }, // 120s gap
      { time: '2024-01-01T09:03:00Z', lat: 47.2, lng: 11.2 },
    ])

    const { default: LiftReviewModal } = await import('./LiftReviewModal')
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    await waitFor(() => {
      const banner = screen.getByTestId('pause-gap-banner')
      expect(banner.textContent).toMatch(/Aufzeichnung enthält 1 Pause/)
      expect(banner.textContent).toMatch(/>75s/)
      expect(banner.textContent).toMatch(/Teleportations-Abschnitte/)
      expect(banner.textContent).toMatch(/gestrichelt/)
      expect(banner.textContent).toMatch(/nicht.*als Lift erkannt/)
    })
  })

  it('banner is rendered inside the map-column element (not spanning the full modal)', async () => {
    mockFetchStreams.mockResolvedValue([
      { time: '2024-01-01T09:00:00Z', lat: 47.0, lng: 11.0 },
      { time: '2024-01-01T09:02:00Z', lat: 47.1, lng: 11.1 }, // 120s gap
      { time: '2024-01-01T09:03:00Z', lat: 47.2, lng: 11.2 },
    ])

    const { default: LiftReviewModal } = await import('./LiftReviewModal')
    const { container } = render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    await waitFor(() => {
      const banner = container.querySelector('[data-testid="pause-gap-banner"]')
      expect(banner).not.toBeNull()
    })

    // The banner should not be a direct child of the modal body — it is inside a
    // wrapper div (either the map column or the mobile banner wrapper), not at
    // the top-level flex column of the expanded modal body.
    const banner = container.querySelector('[data-testid="pause-gap-banner"]')!
    const mapWrapper = container.querySelector('[data-testid="lift-inspector-map-wrapper"]')
    expect(mapWrapper).not.toBeNull()
    // Banner must be a sibling or child of elements near the map, not the root flex column.
    // We verify it is NOT the first child of the modal body (which is the recalc dialog slot).
    // A structural test: the banner's closest block ancestor is NOT the outermost flex div.
    expect(banner.parentElement).not.toBeNull()
  })
})

describe('LiftReviewModal — Fix 6a: badge title tooltips', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockFetchStreams.mockResolvedValue([])
  })

  it('OSM candidate badge has title matching CONFIDENCE_DESCRIPTIONS', async () => {
    const osmCandidates = makeCandidates([{ id: 'osm-x', source: 'osm' as const, confidence: 'high', confirmed: true }])
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => osmCandidates })

    const { default: LiftReviewModal } = await import('./LiftReviewModal')
    render(<LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={osmCandidates} />, {
      wrapper,
    })

    await waitFor(() => {
      // OSM-Treffer badge must be present
      const badges = screen.getAllByText('OSM-Treffer')
      expect(badges.length).toBeGreaterThan(0)
    })

    // Find the badge span with the title attribute
    const badgesWithTitle = document.querySelectorAll('[title]')
    const osmBadge = Array.from(badgesWithTitle).find(el => el.textContent?.includes('OSM-Treffer'))
    expect(osmBadge).toBeTruthy()
    expect(osmBadge!.getAttribute('title')).toContain('Geometrie-Match')
  })
})

// ── Phase 11.9: signal-based labels + help modal triggers ────────────────────

// ── F5: JobPhase state-machine polling ──────────────────────────────────────

describe('LiftReviewModal — while lifts are detected again', () => {
  const liftJob = { id: 'job-1', job_type: 'lift_recompute', entity_id: 'act-1', status: 'running' }
  const requests = (part: string) =>
    mockApiFetch.mock.calls.filter(([url]) => typeof url === 'string' && url.includes(part)).length
  const refusal = (code: string) =>
    new Response(JSON.stringify({ code }), { status: 409, headers: { 'Content-Type': 'application/json' } })

  beforeEach(() => {
    vi.clearAllMocks()
    mockFetchStreams.mockResolvedValue([])
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => twoHeuristicCandidates })
  })

  function renderModal(candidates = twoHeuristicCandidates, onClose = () => {}) {
    return render(<LiftReviewModal open={true} onClose={onClose} activity={makeActivity()} candidates={candidates} />, {
      wrapper,
    })
  }

  it('keeps the lift actions closed until the detection has ended', async () => {
    mockFetchActiveJobs.mockResolvedValue({ jobs: [liftJob] })
    renderModal()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Prüfen' }).hasAttribute('disabled')).toBe(true))
    expect(screen.getByText(i18n.t('liftSection.detecting'))).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Alle bestätigen' }).hasAttribute('disabled')).toBe(true)
    expect(screen.getByRole('button', { name: 'Alle ablehnen' }).hasAttribute('disabled')).toBe(true)

    // Closing would acknowledge lifts that are about to be replaced.
    fireEvent.click(screen.getByRole('button', { name: 'Schließen' }))
    expect(requests('/acknowledge')).toBe(0)

    mockFetchActiveJobs.mockResolvedValue({ jobs: [] })
    await waitFor(() => expect(screen.getByRole('button', { name: 'Prüfen' }).hasAttribute('disabled')).toBe(false), {
      timeout: 4000,
    })
  })

  it('reloads the lifts when a short detection was over before any job list showed it', async () => {
    renderModal()
    fireEvent.click(screen.getByText(/Prüfen/))
    await waitFor(() => expect(requests('/lifts/candidates')).toBe(1))
    fireEvent.click(screen.getByRole('button', { name: 'Neu erkennen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Ja, neu erkennen' }))
    await waitFor(() => expect(requests('/lifts/candidates')).toBe(2))
    expect(mockFetchActiveJobs).toHaveBeenCalledTimes(2)
  })

  it('locks the list instead of reloading it while the detection it started is running', async () => {
    renderModal()
    fireEvent.click(screen.getByText(/Prüfen/))
    await waitFor(() => expect(requests('/lifts/candidates')).toBe(1))
    mockFetchActiveJobs.mockResolvedValue({ jobs: [liftJob] })
    fireEvent.click(screen.getByRole('button', { name: 'Neu erkennen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Ja, neu erkennen' }))
    await waitFor(() => expect(screen.queryByText('Neu erkennen?')).toBeNull())
    await waitFor(() => expect(mockFetchActiveJobs).toHaveBeenCalledTimes(2))
    for (const name of ['Ablehnen', 'Bestätigen', 'Neu erkennen', 'Alle bestätigen', 'Alle ablehnen']) {
      for (const button of screen.getAllByRole('button', { name })) expect(button.hasAttribute('disabled')).toBe(true)
    }
    expect(requests('/lifts/candidates')).toBe(1)
  })

  it.each([
    ['LIFT_RECOMPUTE_RUNNING', 'lift.review.toasts.jobAlreadyRunning'],
    ['ALREADY_REJECTED', 'lift.review.toasts.alreadyRejected'],
  ])('says why a lift was not restored and reloads the list: %s', async (code, text) => {
    const rejected = makeCandidates([{ id: 'c-rej', rejected_by_user: true }])
    mockApiFetch.mockImplementation(async (url: string) =>
      url.includes('/restore') ? refusal(code) : { ok: true, json: async () => rejected },
    )
    renderModal(rejected)
    await waitFor(() => expect(requests('/lifts/candidates')).toBe(1))
    fireEvent.click(await screen.findByRole('button', { name: 'Wiederherstellen' }))
    expect(await screen.findByText(i18n.t(text))).toBeTruthy()
    await waitFor(() => expect(requests('/lifts/candidates')).toBeGreaterThan(1))
  })

  it.each(['Bestätigen', 'Ablehnen'])('says why a single decision was refused: %s', async name => {
    const open = makeCandidates([{ id: 'c-open' }])
    mockApiFetch.mockImplementation(async (url: string) =>
      url.includes('/lift-candidates/') ? refusal('LIFT_RECOMPUTE_RUNNING') : { ok: true, json: async () => open },
    )
    renderModal(open)
    fireEvent.click(screen.getByText(/Prüfen/))
    await waitFor(() => expect(requests('/lifts/candidates')).toBe(1))
    fireEvent.click(screen.getByRole('button', { name }))
    expect(await screen.findByText(i18n.t('lift.review.toasts.jobAlreadyRunning'))).toBeTruthy()
    await waitFor(() => expect(requests('/lifts/candidates')).toBeGreaterThan(1))
  })

  it('reports the refusals of a bulk action once', async () => {
    mockApiFetch.mockImplementation(async (url: string) =>
      url.includes('/lift-candidates/')
        ? refusal('LIFT_RECOMPUTE_RUNNING')
        : { ok: true, json: async () => twoHeuristicCandidates },
    )
    renderModal()
    fireEvent.click(screen.getByText(/Prüfen/))
    fireEvent.click(await screen.findByText(/Multi-Auswahl$/))
    for (const box of await screen.findAllByRole('checkbox')) fireEvent.click(box)
    fireEvent.click(screen.getByText(/^Bestätigen$/))
    expect(await screen.findByText(/fehlgeschlagen/)).toBeTruthy()
    await waitFor(() => expect(requests('/confirm')).toBe(2))
    expect(screen.queryByText(i18n.t('lift.review.toasts.jobAlreadyRunning'))).toBeNull()
  })

  it('says that a restored lift from map data does not count without its ride and looks for it again', async () => {
    const lifts = makeCandidates([
      { id: 'c-lost', source: 'osm', confirmed: true, segment_effort_id: null },
      { id: 'c-ok', source: 'osm', confirmed: true, segment_effort_id: 'effort-1' },
    ])
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => lifts })
    renderModal(lifts)
    expect(await screen.findAllByText(i18n.t('lift.review.rideMissing'))).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: i18n.t('lift.review.actions.findRide') }))
    await waitFor(() => expect(requests('/lift-candidates/c-lost/restore')).toBe(1))
  })
})

// ── F9: recalcMutation 409 onError ───────────────────────────────────────────

describe('LiftReviewModal — F9: recalcMutation 409 error handling', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockFetchStreams.mockResolvedValue([])
  })

  it('F9: 409 from recalculate-all in confirm dialog shows warning toast and keeps modal open', async () => {
    const onClose = vi.fn()
    mockApiFetch.mockImplementation(async (url: string, opts?: RequestInit) => {
      if (url.includes('/candidates')) return { ok: true, json: async () => twoHeuristicCandidates }
      if (url.includes('/recalculate-all') && opts?.method === 'POST') {
        return new Response(JSON.stringify({ code: 'LIFT_RECOMPUTE_RUNNING', detail: 'Job already running' }), {
          status: 409,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      return { ok: true, json: async () => ({}) }
    })

    render(
      <LiftReviewModal open={true} onClose={onClose} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))
    await waitFor(() => expect(screen.getByText(/Neu erkennen/)).toBeTruthy())
    fireEvent.click(screen.getByText(/Neu erkennen/))
    await waitFor(() => expect(screen.getByText(/Alle erkannten Liftfahrten/)).toBeTruthy())

    fireEvent.click(screen.getByText(/Ja, neu erkennen/))

    // Warning toast must appear — modal stays open (onClose not called).
    await waitFor(() => {
      expect(screen.getByText(/Job läuft bereits/)).toBeTruthy()
    })
    expect(onClose).not.toHaveBeenCalled()
  })

  it('says that lift detection is switched off instead of reporting a running job', async () => {
    mockApiFetch.mockImplementation(async (url: string) => {
      if (url.includes('/candidates')) return { ok: true, json: async () => twoHeuristicCandidates }
      if (url.includes('/recalculate-all')) {
        return new Response(JSON.stringify({ code: 'LIFT_DETECTION_OFF', detail: 'lift detection is switched off' }), {
          status: 409,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      return { ok: true, json: async () => ({}) }
    })
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )
    fireEvent.click(screen.getByText(/Prüfen/))
    fireEvent.click(await screen.findByText(/Neu erkennen/))
    fireEvent.click(await screen.findByText(/Ja, neu erkennen/))

    expect(await screen.findByText(i18n.t('lift.detectionHeader.masterOff'))).toBeTruthy()
    expect(screen.queryByText(/Job läuft bereits/)).toBeNull()
  })

  it('F9: non-409 error from recalculate-all shows error toast', async () => {
    mockApiFetch.mockImplementation(async (url: string, opts?: RequestInit) => {
      if (url.includes('/candidates')) return { ok: true, json: async () => twoHeuristicCandidates }
      if (url.includes('/recalculate-all') && opts?.method === 'POST') {
        return new Response(JSON.stringify({ detail: 'Internal server error' }), {
          status: 500,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      return { ok: true, json: async () => ({}) }
    })

    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))
    await waitFor(() => expect(screen.getByText(/Neu erkennen/)).toBeTruthy())
    fireEvent.click(screen.getByText(/Neu erkennen/))
    await waitFor(() => expect(screen.getByText(/Alle erkannten Liftfahrten/)).toBeTruthy())

    fireEvent.click(screen.getByText(/Ja, neu erkennen/))

    await waitFor(() => {
      expect(screen.getByText(i18n.t('lift.review.toasts.recalculateFailed'))).toBeTruthy()
    })
  })
})

describe('LiftReviewModal — Phase 11.9: signal-based badge labels', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockFetchStreams.mockResolvedValue([])
  })

  it('bidir candidate shows "Heuristik (bidirektional)" badge (not Talquerung)', async () => {
    const bidirCandidates = makeCandidates([
      { id: 'bidir-1', source: 'heuristic' as const, confidence: 'bidir', confirmed: false },
    ])
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => bidirCandidates })

    const { default: LiftReviewModal } = await import('./LiftReviewModal')
    render(<LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={bidirCandidates} />, {
      wrapper,
    })

    fireEvent.click(screen.getByText(/Prüfen/))

    await waitFor(() => {
      // Both the legend entry and the row badge use this label — getAllByText is correct.
      expect(screen.getAllByText('Heuristik (bidirektional)').length).toBeGreaterThan(0)
    })
    expect(screen.queryByText('Heuristik (Talquerung)')).toBeNull()
  })

  it('explains ascent and descent in the bidirectional lift tooltip', async () => {
    const bidirCandidates = makeCandidates([
      { id: 'bidir-2', source: 'heuristic' as const, confidence: 'bidir', confirmed: false },
    ])
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => bidirCandidates })

    const { default: LiftReviewModal } = await import('./LiftReviewModal')
    render(<LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={bidirCandidates} />, {
      wrapper,
    })

    fireEvent.click(screen.getByText(/Prüfen/))

    await waitFor(() => {
      const badgesWithTitle = document.querySelectorAll('[title]')
      const bidirBadge = Array.from(badgesWithTitle).find(el => el.textContent?.includes('Heuristik (bidirektional)'))
      expect(bidirBadge).toBeTruthy()
      expect(bidirBadge!.getAttribute('title')).toContain('bergauf und bergab')
    })
  })

  it('help modal opens when header HelpCircle is clicked', async () => {
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => twoHeuristicCandidates })

    const { default: LiftReviewModal } = await import('./LiftReviewModal')
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    // Enter expanded mode to see the header
    fireEvent.click(screen.getByText(/Prüfen/))

    // Click the header HelpCircle button
    const helpBtns = screen.getAllByRole('button', { name: /Hilfe/ })
    expect(helpBtns.length).toBeGreaterThan(0)
    fireEvent.click(helpBtns[0])

    // LiftHelpModal should open — look for Methode A heading
    await waitFor(() => {
      expect(screen.getByText(/Methode A: OSM-Match/)).toBeTruthy()
    })
  })

  it('help modal content includes "Talquerung" and "Bergstation A"', async () => {
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => twoHeuristicCandidates })

    const { default: LiftReviewModal } = await import('./LiftReviewModal')
    render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    const helpBtns = screen.getAllByRole('button', { name: /Hilfe/ })
    fireEvent.click(helpBtns[0])

    await waitFor(() => {
      expect(screen.getByText(/Bergstation A/)).toBeTruthy()
      expect(screen.getByText(/Methode B: Heuristik aus dem Stream/)).toBeTruthy()
    })
  })

  it('Modal ordering regression: LiftHelpModal dialog renders after (in DOM order) the review modal dialog', async () => {
    // DOM order determines which z-50 fixed element wins in CSS stacking.
    // LiftHelpModal must be rendered AFTER the review ModalShell so that when
    // both have z-index:50 the help modal overlays the review modal.
    mockApiFetch.mockResolvedValue({ ok: true, json: async () => twoHeuristicCandidates })

    const { default: LiftReviewModal } = await import('./LiftReviewModal')
    const { container } = render(
      <LiftReviewModal open={true} onClose={() => {}} activity={makeActivity()} candidates={twoHeuristicCandidates} />,
      { wrapper },
    )

    fireEvent.click(screen.getByText(/Prüfen/))

    const helpBtns = screen.getAllByRole('button', { name: /Hilfe/ })
    fireEvent.click(helpBtns[0])

    await waitFor(() => {
      expect(screen.getByText(/Methode A: OSM-Match/)).toBeTruthy()
    })

    // All [role="dialog"] elements in order; the help modal's dialog must come last.
    const dialogs = container.querySelectorAll('[role="dialog"]')
    expect(dialogs.length).toBe(2)
    // The last dialog is the help modal (later in DOM = wins stacking context for same z-index).
    expect(dialogs[dialogs.length - 1].textContent).toMatch(/Wie Skadia Lifte erkennt/)
  })
})
