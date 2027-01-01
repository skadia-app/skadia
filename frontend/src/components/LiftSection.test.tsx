import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import LiftSection from './LiftSection'
import { ToastContainer } from '@/components/Toast'
import { i18n } from '@/i18n/i18n'
import { ToastProvider } from '@/lib/toast'
import type { Activity, LiftCandidate } from '@/api/types'

// Mock apiFetch — tests verify which endpoints get called
vi.mock('@/lib/auth', () => ({
  apiFetch: vi.fn(),
}))

vi.mock('@/api/jobs', () => ({
  fetchActiveJobs: vi.fn(),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))

import { apiFetch } from '@/lib/auth'
import { fetchActiveJobs } from '@/api/jobs'
const mockApiFetch = apiFetch as ReturnType<typeof vi.fn>

function makeActivity(overrides: Partial<Activity> = {}): Activity {
  return {
    id: 'act-1',
    user_id: 'user-1',
    title: 'Test Activity',
    sport_type: 'cycling',
    started_at: '2024-01-01T08:00:00Z',
    elapsed_time_s: 7200,
    has_gps: true,
    is_virtual: false,
    tags: [],
    lift_count: 2,
    lift_distance_m: 3000,
    lift_ascent_m: 400,
    lift_descent_m: 380,
    lift_duration_s: 600,
    distance_m: 20000,
    elevation_gain_m: 800,
    elevation_loss_m: 750,
    exclude_lift_subtraction: false,
    ...overrides,
  } as Activity
}

function makeCandidates(overrides: Partial<LiftCandidate>[] = []): LiftCandidate[] {
  return overrides.map((o, i) => ({
    id: `cand-${i}`,
    activity_id: 'act-1',
    started_at: '2024-01-01T09:00:00Z',
    ended_at: '2024-01-01T09:05:00Z',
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

describe('LiftSection', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(fetchActiveJobs).mockResolvedValue({ jobs: [], pending_enrichments: 0 })
    // Default: return empty candidates list
    mockApiFetch.mockResolvedValue({
      ok: true,
      json: () => Promise.resolve([]),
    })
  })

  it('shows bidirectional elevation for candidate with descent_m > 0', async () => {
    const candidates = makeCandidates([{ ascent_m: 200, descent_m: 180, confirmed: false }])
    mockApiFetch.mockImplementation((url: string) => {
      if (url.includes('/lifts/candidates')) {
        return Promise.resolve({ ok: true, json: () => Promise.resolve(candidates) })
      }
      return Promise.resolve({ ok: true, json: () => Promise.resolve({}) })
    })

    render(<LiftSection activity={makeActivity()} onToggleExclude={async () => {}} />, { wrapper })

    // Wait for candidates to load
    const items = await screen.findAllByText(
      (_content, element) => element?.textContent?.includes('+200 m / −180 m') ?? false,
    )
    expect(items.length).toBeGreaterThan(0)
  })

  it.each([
    [/Bestätigen/, { confirmed: false }],
    [/Verwerfen/, { confirmed: false }],
    [/Rückgängig/, { confirmed: true }],
  ])('says why a decision was refused and reloads the lifts: %s', async (name, lift) => {
    const lists = () => mockApiFetch.mock.calls.filter(([url]) => url.includes('/lifts/candidates')).length
    mockApiFetch.mockImplementation(async (url: string) =>
      url.includes('/lifts/candidates')
        ? { ok: true, json: async () => makeCandidates([lift]) }
        : new Response(JSON.stringify({ code: 'LIFT_RECOMPUTE_RUNNING' }), {
            status: 409,
            headers: { 'Content-Type': 'application/json' },
          }),
    )
    render(<LiftSection activity={makeActivity({ lift_count: 1 })} onToggleExclude={async () => {}} />, { wrapper })
    fireEvent.click(await screen.findByRole('button', { name }))
    expect(await screen.findByText(i18n.t('lift.review.toasts.jobAlreadyRunning'))).toBeInTheDocument()
    await waitFor(() => expect(lists()).toBeGreaterThan(1))
  })

  it('shows the start of a lift in the time zone of the activity', async () => {
    mockApiFetch.mockImplementation((url: string) =>
      Promise.resolve({
        ok: true,
        json: () => Promise.resolve(url.includes('/lifts/candidates') ? makeCandidates([{}]) : {}),
      }),
    )
    render(<LiftSection activity={makeActivity({ timezone: 'Asia/Tokyo' })} onToggleExclude={async () => {}} />, {
      wrapper,
    })
    expect(await screen.findByText(/18:00 ·/)).toBeInTheDocument()
  })

  it('shows only heuristic candidates in sub-list, not OSM', async () => {
    const candidates = makeCandidates([
      { id: 'h-confirmed', source: 'heuristic', confirmed: true, ascent_m: 150, descent_m: 0 },
      { id: 'h-open', source: 'heuristic', confirmed: false, ascent_m: 120, descent_m: 0 },
      { id: 'osm-1', source: 'osm', confirmed: true, ascent_m: 200, descent_m: 0 },
    ])
    mockApiFetch.mockImplementation((url: string) => {
      if (url.includes('/lifts/candidates')) {
        return Promise.resolve({ ok: true, json: () => Promise.resolve(candidates) })
      }
      return Promise.resolve({ ok: true, json: () => Promise.resolve({}) })
    })

    render(<LiftSection activity={makeActivity({ lift_count: 2 })} onToggleExclude={async () => {}} />, { wrapper })

    // Both heuristic candidates should appear (confirmed + unconfirmed)
    const bestätigt = await screen.findAllByText(/bestätigt/)
    expect(bestätigt.length).toBeGreaterThanOrEqual(1)

    const offen = await screen.findAllByText(/offen/)
    expect(offen.length).toBeGreaterThanOrEqual(1)

    // OSM candidate should NOT appear in the sub-list (no third item row for it)
    // The OSM candidate has ascent_m=200 while h-confirmed has 150 and h-open has 120
    // We check that only two candidate rows exist in the heuristic sub-list
    const rückgängigButtons = screen.getAllByText(/Rückgängig/)
    expect(rückgängigButtons).toHaveLength(1) // only one confirmed heuristic

    const bestätigenButtons = screen.getAllByText(/✓ Bestätigen/)
    expect(bestätigenButtons).toHaveLength(1) // only one unconfirmed heuristic
  })

  it('clicking Rückgängig calls PATCH .../unconfirm endpoint', async () => {
    const candidates = makeCandidates([
      { id: 'h-confirmed', source: 'heuristic', confirmed: true, ascent_m: 300, descent_m: 0 },
    ])
    mockApiFetch.mockImplementation((url: string) => {
      if (url.includes('/lifts/candidates')) {
        return Promise.resolve({ ok: true, json: () => Promise.resolve(candidates) })
      }
      return Promise.resolve({ ok: true, json: () => Promise.resolve({}) })
    })

    render(<LiftSection activity={makeActivity({ lift_count: 1 })} onToggleExclude={async () => {}} />, { wrapper })

    const btn = await screen.findByText(/Rückgängig/)
    fireEvent.click(btn)

    // Wait for the mutation to fire — apiFetch is async
    await waitFor(() => {
      const calls = mockApiFetch.mock.calls
      const unconfirmCall = calls.find((args: unknown[]) => {
        const url = args[0] as string | undefined
        const opts = args[1] as RequestInit | undefined
        return !!url && url.includes('/lift-candidates/h-confirmed/unconfirm') && opts?.method === 'PATCH'
      })
      expect(unconfirmCall).toBeTruthy()
    })
  })

  it('shows what the server answered when a confirmation fails', async () => {
    mockApiFetch.mockImplementation(async (url: string) =>
      url.includes('/lifts/candidates')
        ? { ok: true, json: async () => makeCandidates([{ id: 'h-open' }]) }
        : new Response(JSON.stringify({ message: 'boom' }), {
            status: 500,
            headers: { 'Content-Type': 'application/json' },
          }),
    )
    render(<LiftSection activity={makeActivity({ lift_count: 1 })} onToggleExclude={async () => {}} />, { wrapper })
    fireEvent.click(await screen.findByText(/✓ Bestätigen/))
    expect(await screen.findByText('boom')).toBeInTheDocument()
  })

  it('accepts no decision while the lifts are detected again', async () => {
    const job = { job_type: 'lift_recompute', entity_id: 'act-1', status: 'running' }
    vi.mocked(fetchActiveJobs).mockResolvedValue({ jobs: [job as never], pending_enrichments: 0 })
    const candidates = makeCandidates([{ id: 'open' }, { id: 'done', confirmed: true }])
    mockApiFetch.mockResolvedValue({ ok: true, json: () => Promise.resolve(candidates) })
    render(<LiftSection activity={makeActivity()} onToggleExclude={async () => {}} />, { wrapper })
    expect((await screen.findByRole('status')).textContent).toBe('Lifte werden neu erkannt …')
    for (const name of ['✓ Bestätigen', '✗ Verwerfen', 'Rückgängig']) {
      expect((await screen.findByRole('button', { name })).hasAttribute('disabled')).toBe(true)
    }
  })

  it('shows singular Liftfahrt for liftCount === 1', async () => {
    mockApiFetch.mockResolvedValue({ ok: true, json: () => Promise.resolve([]) })

    render(<LiftSection activity={makeActivity({ lift_count: 1 })} onToggleExclude={async () => {}} />, { wrapper })

    const headline = await screen.findByText(/1 Liftfahrt/)
    expect(headline).toBeTruthy()
    // Must NOT say "Liftfahrten"
    expect(headline.textContent).not.toMatch(/1 Liftfahrten/)
  })

  it('shows plural Liftfahrten for liftCount === 2', async () => {
    mockApiFetch.mockResolvedValue({ ok: true, json: () => Promise.resolve([]) })

    render(<LiftSection activity={makeActivity({ lift_count: 2 })} onToggleExclude={async () => {}} />, { wrapper })

    const headline = await screen.findByText(/2 Liftfahrten/)
    expect(headline).toBeTruthy()
  })

  it('says that the candidates could not be loaded and reads them again on request', async () => {
    let answer = () => new Response('boom', { status: 500 })
    mockApiFetch.mockImplementation(async () => answer())

    render(<LiftSection activity={makeActivity({ lift_count: 1 })} onToggleExclude={async () => {}} />, { wrapper })

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Die erkannten Liftfahrten konnten nicht geladen werden.',
    )

    answer = () => new Response(JSON.stringify(makeCandidates([{}])))
    fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByText(/✓ Bestätigen/)).toBeTruthy()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('treats null candidate responses as an empty list', async () => {
    mockApiFetch.mockResolvedValue({ ok: true, json: () => Promise.resolve(null) })

    render(<LiftSection activity={makeActivity({ lift_count: 1 })} onToggleExclude={async () => {}} />, { wrapper })

    expect(await screen.findByText(/1 Liftfahrt/)).toBeTruthy()
    expect(screen.queryByText(/unbestätigt/)).toBeNull()
  })

  it('shows review banner when lifts_acknowledged_at is null and unreviewed candidates exist', async () => {
    const candidates = makeCandidates([
      { id: 'h-0', source: 'heuristic', confirmed: false, rejected_by_user: false },
      { id: 'h-1', source: 'heuristic', confirmed: false, rejected_by_user: false },
    ])
    mockApiFetch.mockImplementation((url: string) => {
      if (url.includes('/lifts/candidates')) {
        return Promise.resolve({ ok: true, json: () => Promise.resolve(candidates) })
      }
      return Promise.resolve({ ok: true, json: () => Promise.resolve({}) })
    })

    render(
      <LiftSection
        activity={makeActivity({ lift_count: 2, lifts_acknowledged_at: null })}
        onToggleExclude={async () => {}}
      />,
      { wrapper },
    )

    const banner = await screen.findByText(/2 Liftfahrten unbestätigt/)
    expect(banner).toBeTruthy()
  })

  it('keeps review entry visible after acknowledgement when unreviewed candidates remain', async () => {
    const candidates = makeCandidates([{ id: 'h-0', source: 'heuristic', confirmed: false, rejected_by_user: false }])
    mockApiFetch.mockImplementation((url: string) => {
      if (url.includes('/lifts/candidates')) {
        return Promise.resolve({ ok: true, json: () => Promise.resolve(candidates) })
      }
      return Promise.resolve({ ok: true, json: () => Promise.resolve({}) })
    })

    render(
      <LiftSection
        activity={makeActivity({ lift_count: 1, lifts_acknowledged_at: '2024-01-01T10:00:00Z' })}
        onToggleExclude={async () => {}}
      />,
      { wrapper },
    )

    expect(await screen.findByText(/1 Liftfahrt unbestätigt/)).toBeTruthy()
  })

  it('stays visible with a way to the review when all lifts are rejected', async () => {
    const candidates = makeCandidates([{ rejected_by_user: true }, { rejected_by_user: true, source: 'osm' }])
    mockApiFetch.mockResolvedValue({ ok: true, json: () => Promise.resolve(candidates) })
    const onOpenReview = vi.fn()

    render(
      <LiftSection
        activity={makeActivity({ lift_count: 0 })}
        onToggleExclude={async () => {}}
        onOpenReview={onOpenReview}
      />,
      { wrapper },
    )

    expect(await screen.findByText('2 Liftfahrten abgelehnt')).toBeTruthy()
    expect(screen.queryByText(/unbestätigt|erkannte Fahrten/)).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Prüfen' }))
    expect(onOpenReview).toHaveBeenCalled()
  })

  it('shows singular "1 Liftfahrt unbestätigt" when unreviewedCount === 1', async () => {
    const candidates = makeCandidates([{ id: 'h-0', source: 'heuristic', confirmed: false, rejected_by_user: false }])
    mockApiFetch.mockImplementation((url: string) => {
      if (url.includes('/lifts/candidates')) {
        return Promise.resolve({ ok: true, json: () => Promise.resolve(candidates) })
      }
      return Promise.resolve({ ok: true, json: () => Promise.resolve({}) })
    })

    render(
      <LiftSection
        activity={makeActivity({ lift_count: 1, lifts_acknowledged_at: null })}
        onToggleExclude={async () => {}}
      />,
      { wrapper },
    )

    const banner = await screen.findByText(/1 Liftfahrt unbestätigt/)
    expect(banner).toBeTruthy()
    expect(banner.textContent).not.toMatch(/1 Liftfahrten/)
  })

  it('keeps review entry visible when activity-specific lift detection is disabled', async () => {
    render(
      <LiftSection
        activity={makeActivity({
          lift_count: 0,
          lifts_acknowledged_at: null,
          lift_detection_osm_override: false,
          lift_detection_heuristic_override: false,
        })}
        onToggleExclude={async () => {}}
        onOpenReview={() => {}}
      />,
      { wrapper },
    )

    expect(await screen.findByText(/Lift-Erkennung für diese Aktivität deaktiviert/)).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Prüfen' })).toBeTruthy()
  })

  it('keeps disabled detection review entry visible after acknowledgement', async () => {
    render(
      <LiftSection
        activity={makeActivity({
          lift_count: 0,
          lifts_acknowledged_at: '2024-01-01T10:00:00Z',
          lift_detection_osm_override: false,
          lift_detection_heuristic_override: false,
        })}
        onToggleExclude={async () => {}}
        onOpenReview={() => {}}
      />,
      { wrapper },
    )

    expect(await screen.findByText(/Lift-Erkennung für diese Aktivität deaktiviert/)).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Prüfen' })).toBeTruthy()
  })
})
