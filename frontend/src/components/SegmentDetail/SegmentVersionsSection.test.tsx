import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { Segment, SegmentVersionPeriod, SegmentVersions } from '@/api/segments'
import { i18n } from '@/i18n/i18n'
import * as taskSchedule from '@/lib/taskSchedule'
import { useSegmentVersionHistory } from './useSegmentVersionHistory'
import { buildVersionTimeline, SegmentVersionsSection } from './SegmentVersionsSection'

const mocks = vi.hoisted(() => ({
  fetchSegment: vi.fn(),
  fetchSegmentVersions: vi.fn(),
  updateSegment: vi.fn(),
  updateSegmentVersion: vi.fn(),
  deleteSegmentVersion: vi.fn(),
  openModal: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/segments', async () => {
  const actual = await vi.importActual<typeof import('@/api/segments')>('@/api/segments')
  return {
    ...actual,
    fetchSegment: mocks.fetchSegment,
    fetchSegmentVersions: mocks.fetchSegmentVersions,
    updateSegment: mocks.updateSegment,
    updateSegmentVersion: mocks.updateSegmentVersion,
    deleteSegmentVersion: mocks.deleteSegmentVersion,
  }
})

vi.mock('@/providers/UserProvider', async importOriginal => ({
  ...(await importOriginal<typeof import('@/providers/UserProvider')>()),
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))

vi.mock('@/lib/modal', () => ({
  useModal: () => ({ openModal: mocks.openModal }),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

function makeSegment(overrides: Partial<Segment> = {}): Segment {
  return {
    id: 'seg-1',
    state: 'state-1',
    name: 'Waldweg',
    sport_group: 'bike',
    segment_type: 'trail',
    segment_type_meta: { surface: 'Asphalt' },
    effort_count: 5,
    athlete_count: 2,
    ridden_count: 3,
    is_favorite: false,
    visibility: 'public',
    created_by: 'owner-1',
    created_at: '2026-01-01T00:00:00Z',
    bidirectional: true,
    ...overrides,
  }
}

function makeVersion(overrides: Partial<SegmentVersionPeriod> = {}): SegmentVersionPeriod {
  return {
    id: 'v-1',
    position: 1,
    valid_from_at: null,
    valid_until_at: null,
    is_current: true,
    leaderboard_group_id: 'g-1',
    comparable_with_previous: false,
    reversed: false,
    ...overrides,
  }
}

function renderSection(
  segment: Segment = makeSegment(),
  opts: { viewerId?: string; ownRun?: boolean; admin?: boolean } = { viewerId: 'owner-1', ownRun: false },
) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  function Section() {
    const history = useSegmentVersionHistory(segment, opts.viewerId, opts.admin)
    return (
      <>
        <SegmentVersionsSection segment={segment} history={history} ownRun={opts.ownRun ?? false} />
        {history.overlay && (
          <button type="button" onClick={history.hide}>
            {history.overlay.label}
          </button>
        )}
      </>
    )
  }
  const view = render(
    <QueryClientProvider client={qc}>
      <Section />
    </QueryClientProvider>,
  )
  return { qc, ...view }
}

describe('buildVersionTimeline', () => {
  it('inserts gaps between versions and after an ended final version, newest first', () => {
    const v1 = makeVersion({ id: 'v1', position: 1, valid_from_at: null, valid_until_at: '2026-10-01T00:00:00Z' })
    const v2 = makeVersion({
      id: 'v2',
      position: 2,
      valid_from_at: '2026-10-15T00:00:00Z',
      valid_until_at: '2026-11-01T00:00:00Z',
      is_current: false,
    })
    const items = buildVersionTimeline([v1, v2])
    expect(items.map(i => (i.kind === 'gap' ? `gap:${i.from}->${i.until}` : i.version.id))).toEqual([
      'gap:2026-11-01T00:00:00Z->null',
      'v2',
      'gap:2026-10-01T00:00:00Z->2026-10-15T00:00:00Z',
      'v1',
    ])
  })
})

describe('SegmentVersionsSection', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
    vi.spyOn(taskSchedule, 'browserTimeZone').mockReturnValue('Europe/Berlin')
    mocks.fetchSegment.mockReset()
    mocks.fetchSegmentVersions.mockReset()
    mocks.updateSegment.mockReset()
    mocks.updateSegmentVersion.mockReset()
    mocks.deleteSegmentVersion.mockReset()
    mocks.openModal.mockReset()
    mocks.addToast.mockReset()
  })

  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it.each([
    ['owner-1', false, true],
    ['admin', true, true],
    ['viewer', false, false],
  ] as const)('compares only distinct courses for %s', async (viewerId, admin, allowed) => {
    const line = (end: number, reverse = false) =>
      JSON.stringify({
        type: 'LineString',
        coordinates: reverse
          ? [
              [end, 1],
              [0, 1],
            ]
          : [
              [0, 1],
              [end, 1],
            ],
      })
    const versions = [line(1), line(2), line(2, true), line(2)].map((track, i) =>
      makeVersion({
        id: String(i),
        position: i + 1,
        is_current: i === 3,
        valid_from_at: i ? `2024-0${i}-01T00:00:00Z` : null,
        valid_until_at: i === 3 ? null : `2024-0${i + 1}-01T00:00:00Z`,
        track_geojson: track,
        course_differs: allowed ? i === 0 : undefined,
        distance_m: 2410 + i * 100,
      }),
    )
    mocks.fetchSegmentVersions
      .mockResolvedValueOnce({ versions: versions.map(v => ({ ...v, track_geojson: undefined })), sports: [] })
      .mockResolvedValue({ versions, sports: [] })
    const { qc } = renderSection(makeSegment({ track_geojson: line(2) }), { viewerId, admin })
    expect(await screen.findByText('2,41 km')).toBeInTheDocument()
    expect(mocks.fetchSegmentVersions).toHaveBeenCalledExactlyOnceWith('seg-1')
    const toggles = screen.queryAllByRole('button', { name: /Verlauf .* einblenden/ })
    expect(toggles).toHaveLength(allowed ? 1 : 0)
    if (!allowed) return
    fireEvent.click(toggles[0])
    await waitFor(() => expect(toggles[0]).toHaveAttribute('aria-pressed', 'true'))
    expect(mocks.fetchSegmentVersions).toHaveBeenLastCalledWith('seg-1', { includeGeometry: true })
    fireEvent.click(screen.getByRole('button', { name: /Version 1.*01.01.2024/ }))
    expect(toggles[0]).toHaveFocus()
    expect(toggles[0]).toHaveAttribute('aria-pressed', 'false')
    fireEvent.click(toggles[0])
    expect(mocks.fetchSegmentVersions).toHaveBeenCalledTimes(2)
    mocks.fetchSegmentVersions.mockResolvedValue({ versions: versions.slice(1), sports: [] })
    await qc.refetchQueries({ queryKey: ['segment-versions'] })
    await waitFor(() => expect(screen.queryByRole('button', { name: /Version 1.*01.01.2024/ })).toBeNull())
  })

  it('loads earlier lines on demand and retries a failed request from the version list', async () => {
    const earlier = makeVersion({ is_current: false, course_differs: true, valid_until_at: '2024-01-01T00:00:00Z' })
    const future = makeVersion({
      id: 'later',
      position: 2,
      is_current: false,
      course_differs: true,
      valid_from_at: '2098-01-01T00:00:00Z',
      valid_until_at: '2099-01-01T00:00:00Z',
    })
    let fail!: (reason: Error) => void
    const pending = new Promise<SegmentVersions>((_, reject) => {
      fail = reject
    })
    mocks.fetchSegmentVersions
      .mockResolvedValueOnce({ versions: [earlier, future], sports: [] })
      .mockReturnValueOnce(pending)
      .mockResolvedValueOnce({
        versions: [{ ...earlier, track_geojson: '{"type":"LineString","coordinates":[[1,2],[2,3]]}' }, future],
        sports: [],
      })
    renderSection()
    const button = await screen.findByRole('button', { name: /Verlauf .* einblenden/ })
    fireEvent.click(button)
    expect(button).toBeDisabled()
    expect(button).toHaveAttribute('aria-busy', 'true')
    fail(new Error('unavailable'))
    const error = await screen.findByRole('alert')
    expect(button).toBeEnabled()
    fireEvent.click(within(error).getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByRole('button', { name: /Version 1.*01.01.2024/ })).toBeInTheDocument()
    expect(mocks.fetchSegmentVersions).toHaveBeenCalledTimes(3)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('hides the section for imported lifts and checkpoint courses, and shows it for lap courses', async () => {
    mocks.fetchSegmentVersions.mockResolvedValue({ versions: [makeVersion()], sports: [], state: 's1' })

    const { unmount } = renderSection(makeSegment({ segment_type: 'lift', osm_lift_id: 42 }))
    expect(screen.queryByRole('heading', { name: 'Versionen' })).toBeNull()
    expect(mocks.fetchSegmentVersions).not.toHaveBeenCalled()
    unmount()

    const cp = renderSection(makeSegment({ course_kind: 'checkpoint_sequence' }))
    expect(screen.queryByRole('heading', { name: 'Versionen' })).toBeNull()
    expect(mocks.fetchSegmentVersions).not.toHaveBeenCalled()
    cp.unmount()

    renderSection(makeSegment({ segment_type: 'lap' }))
    expect(await screen.findByRole('heading', { name: 'Versionen' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Der Weg hat sich verändert' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Umkehren/i })).toBeNull()
  })

  it('shows always for owner and only from two versions for non-owners (including admins)', async () => {
    const oneVersion: SegmentVersions = { versions: [makeVersion()], sports: [] }
    mocks.fetchSegmentVersions.mockResolvedValue(oneVersion)

    // Non-owner with 1 version: hidden.
    const { unmount } = renderSection(makeSegment(), { viewerId: 'other-user' })
    await waitFor(() => expect(mocks.fetchSegmentVersions).toHaveBeenCalledTimes(1))
    expect(screen.queryByRole('heading', { name: 'Versionen' })).toBeNull()
    unmount()

    // Owner with 1 version: visible with buttons.
    const own = renderSection(makeSegment(), { viewerId: 'owner-1' })
    expect(await screen.findByRole('button', { name: 'Version 1 bearbeiten' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Versionen' })).toBeInTheDocument()
    own.unmount()

    // Non-owner (or admin) with 2 versions: visible read-only; shows note if server sent it.
    mocks.fetchSegmentVersions.mockResolvedValue({
      versions: [
        makeVersion({ id: 'v1', position: 1, valid_until_at: '2026-12-01T00:00:00+01:00', is_current: false }),
        makeVersion({
          id: 'v2',
          position: 2,
          valid_from_at: '2026-12-01T00:00:00+01:00',
          is_current: true,
          note: 'Admin sieht Notiz',
        }),
      ],
      sports: [],
    })
    renderSection(makeSegment(), { viewerId: 'admin-1' })
    expect(await screen.findByText('Admin sieht Notiz')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /bearbeiten/i })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Der Weg hat sich verändert' })).toBeNull()
  })

  it('shows versions newest first with details, reversed only on change, comparability, gaps and recalculation status', async () => {
    mocks.fetchSegmentVersions.mockResolvedValue({
      state: 'state-1',
      sports: [],
      versions: [
        makeVersion({
          id: 'v1',
          position: 1,
          valid_from_at: null,
          valid_until_at: '2026-10-01T00:00:00+02:00',
          is_current: false,
          surface: 'Schotter (grob)',
          sac_scale: 'T2',
          reversed: false,
          comparable_with_previous: false,
        }),
        makeVersion({
          id: 'v2',
          position: 2,
          valid_from_at: '2026-10-15T00:00:00+02:00',
          valid_until_at: '2026-12-01T00:00:00+01:00',
          is_current: false,
          surface: 'Asphalt',
          mtb_scale: 'S1',
          difficulty_color: 'blue',
          reversed: true,
          comparable_with_previous: false,
          note: 'Umgekehrt und neu asphaltiert',
        }),
        makeVersion({
          id: 'v3',
          position: 3,
          valid_from_at: '2026-12-01T00:00:00+01:00',
          valid_until_at: null,
          is_current: true,
          surface: 'Pflaster',
          reversed: true,
          comparable_with_previous: true,
        }),
      ],
    })

    renderSection(makeSegment(), { viewerId: 'owner-1', ownRun: true })
    expect(await screen.findByText('Zeiten werden gerade neu ausgewertet')).toBeInTheDocument()

    const items = await screen.findAllByRole('listitem')
    expect(items).toHaveLength(4) // v3, v2, gap, v1

    // v3 (newest): same reversed as v2 => NO "Umgekehrte Richtung"; comparable with previous.
    expect(within(items[0]).getByText('Version 3')).toBeInTheDocument()
    expect(within(items[0]).getByText('seit 01.12.2026')).toBeInTheDocument()
    expect(within(items[0]).getByText('Pflaster')).toBeInTheDocument()
    expect(within(items[0]).getByText('Zeiten vergleichbar mit vorheriger Version')).toBeInTheDocument()
    expect(within(items[0]).queryByText('Umgekehrte Richtung')).toBeNull()

    // v2: reversed differs from v1 => shows "Umgekehrte Richtung"; not comparable; shows note & scales.
    expect(within(items[1]).getByText('Version 2')).toBeInTheDocument()
    expect(within(items[1]).getByText('15.10.2026 – 30.11.2026')).toBeInTheDocument()
    expect(within(items[1]).getByText('Asphalt')).toBeInTheDocument()
    expect(within(items[1]).getByText('S1')).toBeInTheDocument()
    expect(within(items[1]).getByText('Umgekehrte Richtung')).toBeInTheDocument()
    expect(within(items[1]).getByText('Zeiten nicht vergleichbar mit vorheriger Version')).toBeInTheDocument()
    expect(within(items[1]).getByText('Umgekehrt und neu asphaltiert')).toBeInTheDocument()

    // Gap between v1 and v2.
    expect(within(items[2]).getByText('Keine Version gültig')).toBeInTheDocument()
    expect(within(items[2]).getByText('01.10.2026 – 14.10.2026')).toBeInTheDocument()

    // v1 (oldest): no comparability text, no reversed text.
    expect(within(items[3]).getByText('Version 1')).toBeInTheDocument()
    expect(within(items[3]).getByText('bis 30.09.2026')).toBeInTheDocument()
    expect(within(items[3]).getByText('T2')).toBeInTheDocument()
    expect(within(items[3]).queryByText(/vergleichbar/i)).toBeNull()
    expect(within(items[3]).queryByText('Umgekehrte Richtung')).toBeNull()
  })

  it('hides edit and path-changed controls when versions_read_only is true', async () => {
    mocks.fetchSegmentVersions.mockResolvedValue({
      state: 'state-ro',
      sports: [],
      versions: [
        makeVersion({
          id: 'v1',
          position: 1,
          valid_from_at: null,
          valid_until_at: '2026-10-01T00:00:00+02:00',
          is_current: false,
        }),
      ],
    })
    renderSection(makeSegment({ versions_read_only: true }), { viewerId: 'owner-1' })
    expect(await screen.findByText('Keine Version gültig')).toBeInTheDocument()
    expect(screen.getByText('Version 1')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /bearbeiten/i })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Der Weg hat sich verändert' })).toBeNull()
  })

  it('shows a retryable error alert instead of an empty list when loading fails', async () => {
    mocks.fetchSegmentVersions
      .mockRejectedValueOnce(new Error('network'))
      .mockResolvedValueOnce({ versions: [makeVersion()], sports: [], state: 's1' })

    renderSection(makeSegment(), { viewerId: 'owner-1' })
    expect(await screen.findByRole('alert')).toHaveTextContent('Versionen konnten nicht geladen werden.')
    fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByText('Version 1')).toBeInTheDocument()
  })

  it('edits only note for a first version without start date and skips no-op saves', async () => {
    const seg = makeSegment({ state: 'st-1' })
    const versionsResp: SegmentVersions = {
      state: 'st-1',
      sports: [],
      versions: [makeVersion({ id: 'v1', position: 1, valid_from_at: null, note: 'Alt' })],
    }
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue(versionsResp)
    mocks.updateSegmentVersion.mockResolvedValue({ ...seg, state: 'st-2' })

    renderSection(seg, { viewerId: 'owner-1' })
    const editBtn = await screen.findByRole('button', { name: 'Version 1 bearbeiten' })
    editBtn.focus()
    fireEvent.click(editBtn)

    const dialog = await screen.findByRole('dialog', { name: 'Version 1 bearbeiten' })
    expect(within(dialog).queryByLabelText('Gültig ab')).toBeNull()
    const noteInput = within(dialog).getByLabelText('Notiz (freiwillig)')
    expect(noteInput).toHaveValue('Alt')

    // Saving without any change sends nothing and returns focus to trigger button.
    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(mocks.updateSegmentVersion).not.toHaveBeenCalled()
    expect(editBtn).toHaveFocus()

    // Now edit the note and save.
    fireEvent.click(editBtn)
    const dialog2 = await screen.findByRole('dialog', { name: 'Version 1 bearbeiten' })
    fireEvent.change(within(dialog2).getByLabelText('Notiz (freiwillig)'), { target: { value: '  Neu  ' } })
    fireEvent.click(within(dialog2).getByRole('button', { name: 'Speichern' }))

    await waitFor(() =>
      expect(mocks.updateSegmentVersion).toHaveBeenCalledWith('seg-1', 'v1', { state: 'st-1', note: 'Neu' }),
    )
    expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'success', title: 'Gespeichert' }))
  })

  it('sends valid_from_day only when changed, validates boundaries, handles server errors, zone prompt and conflicts', async () => {
    const seg = makeSegment({ state: 'st-1' })
    const versionsResp: SegmentVersions = {
      state: 'st-1',
      sports: [],
      versions: [
        makeVersion({
          id: 'v1',
          position: 1,
          valid_from_at: '2026-10-01T00:00:00+02:00',
          valid_until_at: '2026-10-15T00:00:00+02:00',
          is_current: false,
        }),
        makeVersion({
          id: 'v2',
          position: 2,
          valid_from_at: '2026-10-15T00:00:00+02:00',
          valid_until_at: '2026-10-25T00:00:00+02:00',
          is_current: false,
          note: 'V2 Notiz',
        }),
        makeVersion({
          id: 'v3',
          position: 3,
          valid_from_at: '2026-10-25T00:00:00+02:00',
          valid_until_at: null,
          is_current: true,
        }),
      ],
    }
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue(versionsResp)

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Version 2 bearbeiten' }))
    const dialog = await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' })
    const dateInput = within(dialog).getByLabelText('Gültig ab')
    expect(dateInput).toHaveValue('2026-10-15')

    // Client-side boundary validation: equal to v1 start -> invalid.
    fireEvent.change(dateInput, { target: { value: '2026-10-01' } })
    expect(dateInput).toHaveAttribute('aria-invalid', 'true')
    expect(within(dialog).getByRole('alert')).toHaveTextContent(/nach dem Beginn der vorherigen Version/)
    expect(within(dialog).getByRole('button', { name: 'Speichern' })).toBeDisabled()

    // Equal to v2 end -> invalid; message names the last allowed day (24.10.2026) from maxBeforeEnd.
    fireEvent.change(dateInput, { target: { value: '2026-10-25' } })
    expect(within(dialog).getByRole('alert')).toHaveTextContent(
      'Der Tag darf höchstens der 24.10.2026 sein, danach gilt diese Version nicht mehr.',
    )

    // Exact boundary days are accepted client-side: first day after v1 start (02.10.) and last day before v2 end (24.10.).
    fireEvent.change(dateInput, { target: { value: '2026-10-02' } })
    expect(dateInput).toHaveAttribute('aria-invalid', 'false')
    expect(within(dialog).getByRole('button', { name: 'Speichern' })).toBeEnabled()
    fireEvent.change(dateInput, { target: { value: '2026-10-24' } })
    expect(dateInput).toHaveAttribute('aria-invalid', 'false')
    expect(within(dialog).getByRole('button', { name: 'Speichern' })).toBeEnabled()

    // Valid date -> server rejects with 422 not_before_end, keeping input and showing last allowed day.
    fireEvent.change(dateInput, { target: { value: '2026-10-12' } })
    mocks.updateSegmentVersion.mockRejectedValueOnce(
      new ApiError(422, '', { code: 'segment_version_start_invalid', reason: 'not_before_end' }),
    )
    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(within(dialog).getByRole('alert')).toHaveTextContent(
        'Der Tag darf höchstens der 24.10.2026 sein, danach gilt diese Version nicht mehr.',
      ),
    )
    expect(dateInput).toHaveValue('2026-10-12')

    // Now test 409 segment_changed: reloads, keeps edited date, refreshes untouched note, no Saved toast.
    fireEvent.change(dateInput, { target: { value: '2026-10-11' } })
    mocks.updateSegmentVersion.mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
    const freshVersions: SegmentVersions = {
      ...versionsResp,
      state: 'st-2',
      versions: versionsResp.versions.map(v => (v.id === 'v2' ? { ...v, note: 'Vom anderen Tab' } : v)),
    }
    mocks.fetchSegmentVersions.mockResolvedValue(freshVersions)
    mocks.fetchSegment.mockResolvedValue({ ...seg, state: 'st-2' })

    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))
    expect(await within(dialog).findByText('Das Segment wurde inzwischen geändert')).toBeInTheDocument()
    expect(dateInput).toHaveValue('2026-10-11')
    expect(within(dialog).getByLabelText('Notiz (freiwillig)')).toHaveValue('Vom anderen Tab')
    expect(mocks.addToast).not.toHaveBeenCalled()

    // Privacy zone confirmation -> retries with privacy_zone_confirmed: true.
    mocks.updateSegmentVersion
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_publish_privacy_confirmation_required' }))
      .mockResolvedValueOnce({ ...seg, state: 'st-3', recalculation_run_id: 'run-1' })

    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.openModal).toHaveBeenCalled())
    const zoneModal = mocks.openModal.mock.calls.at(-1)?.[0]
    expect(zoneModal.title).toBe('In einer privaten Zone')
    zoneModal.buttons.find((b: { label: string }) => b.label === 'Trotzdem freigeben')?.onClick()

    await waitFor(() =>
      expect(mocks.updateSegmentVersion).toHaveBeenLastCalledWith('seg-1', 'v2', {
        state: 'st-2',
        valid_from_day: '2026-10-11',
        time_zone: 'Europe/Berlin',
        privacy_zone_confirmed: true,
      }),
    )
    expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'success', title: 'Gespeichert' }))
  })

  it('explains when the edited version disappeared on conflict instead of closing silently', async () => {
    const seg = makeSegment({ state: 'st-1' })
    const v2 = makeVersion({ id: 'v2', position: 2, valid_from_at: '2026-10-15T00:00:00+02:00' })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions: [makeVersion(), v2] })

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Version 2 bearbeiten' }))
    const dialog = await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' })
    fireEvent.change(within(dialog).getByLabelText('Notiz (freiwillig)'), { target: { value: 'Geändert' } })

    mocks.updateSegmentVersion.mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
    mocks.fetchSegment.mockResolvedValue({ ...seg, state: 'st-2' })
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-2', sports: [], versions: [makeVersion()] })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))

    expect(await within(dialog).findByText('Diese Version gibt es nicht mehr.')).toBeInTheDocument()
    expect(screen.getByRole('dialog')).toBeInTheDocument()
  })

  it('opens the shared SegmentChangeQuestion for "Der Weg hat sich verändert" and sends only version_change', async () => {
    const seg = makeSegment({ state: 'st-open', current_version_valid_from_at: '2026-10-01T00:00:00+02:00' })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-open', sports: [], versions: [makeVersion()] })
    mocks.updateSegment.mockResolvedValue({ ...seg, state: 'st-next', recalculation_run_id: 'run-2' })

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Der Weg hat sich verändert' }))

    // Wait for the snapshot to finish loading and SegmentChangeQuestion to mount.
    const comparable = await screen.findByRole('checkbox')
    const dialog = screen.getByRole('dialog', { name: 'Hat sich der Weg verändert?' })
    // First part only: no correction radio option, comparable unchecked by default.
    expect(within(dialog).queryByRole('radio')).toBeNull()
    expect(comparable).not.toBeChecked()

    fireEvent.change(within(dialog).getByLabelText('Gültig ab'), { target: { value: '2026-10-20' } })
    fireEvent.change(within(dialog).getByLabelText('Notiz (freiwillig)'), { target: { value: 'Neuer Belag' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))

    await waitFor(() =>
      expect(mocks.updateSegment).toHaveBeenCalledWith('seg-1', {
        state: 'st-open',
        version_change: {
          kind: 'changed_since',
          valid_from_day: '2026-10-20',
          time_zone: 'Europe/Berlin',
          comparable: false,
          note: 'Neuer Belag',
        },
      }),
    )
  })

  it('omits valid_from_day when only note is edited and keeps the opening snapshot state on background refreshes', async () => {
    const seg = makeSegment({ state: 'st-open' })
    const v2 = makeVersion({ id: 'v2', position: 2, valid_from_at: '2026-10-15T00:00:00+02:00', note: 'Alt' })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-open', sports: [], versions: [makeVersion(), v2] })
    mocks.updateSegmentVersion.mockResolvedValue({ ...seg, state: 'st-next' })

    const { qc } = renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Version 2 bearbeiten' }))
    const dialog = await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' })

    // Simulate a background refresh delivering a newer state on the list query.
    qc.setQueryData(['segment-versions', 'seg-1', 'owner-1', 'periods'], {
      state: 'st-background',
      sports: [],
      versions: [makeVersion(), v2],
    })
    fireEvent.change(within(dialog).getByLabelText('Notiz (freiwillig)'), { target: { value: 'Nur Notiz' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))

    await waitFor(() =>
      expect(mocks.updateSegmentVersion).toHaveBeenCalledWith('seg-1', 'v2', {
        state: 'st-open',
        note: 'Nur Notiz',
      }),
    )
  })

  it('reloads state on conflict in "Der Weg hat sich verändert" while keeping the draft', async () => {
    const seg = makeSegment({ state: 'st-1', current_version_valid_from_at: '2026-10-01T00:00:00+02:00' })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions: [makeVersion()] })
    mocks.updateSegment
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
      .mockResolvedValueOnce({ ...seg, state: 'st-3' })

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Der Weg hat sich verändert' }))
    await screen.findByRole('checkbox')
    const dialog = screen.getByRole('dialog', { name: 'Hat sich der Weg verändert?' })

    fireEvent.change(within(dialog).getByLabelText('Gültig ab'), { target: { value: '2026-10-20' } })
    fireEvent.change(within(dialog).getByLabelText('Notiz (freiwillig)'), { target: { value: 'Bleibt stehen' } })

    mocks.fetchSegment.mockResolvedValue({ ...seg, state: 'st-2' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))

    expect(await within(dialog).findByText('Das Segment wurde inzwischen geändert')).toBeInTheDocument()
    expect(within(dialog).getByLabelText('Gültig ab')).toHaveValue('2026-10-20')
    expect(within(dialog).getByLabelText('Notiz (freiwillig)')).toHaveValue('Bleibt stehen')

    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mocks.updateSegment).toHaveBeenLastCalledWith('seg-1', {
        state: 'st-2',
        version_change: {
          kind: 'changed_since',
          valid_from_day: '2026-10-20',
          time_zone: 'Europe/Berlin',
          comparable: false,
          note: 'Bleibt stehen',
        },
      }),
    )
  })

  it('names the new version start on conflict in "Der Weg hat sich verändert", resets comparable, and blocks a lost-response duplicate', async () => {
    const seg = makeSegment({ state: 'st-1', current_version_valid_from_at: '2026-10-01T00:00:00+02:00' })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions: [makeVersion()] })

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Der Weg hat sich verändert' }))
    const comparable = await screen.findByRole('checkbox')
    const dialog = screen.getByRole('dialog', { name: 'Hat sich der Weg verändert?' })

    fireEvent.change(within(dialog).getByLabelText('Gültig ab'), { target: { value: '2026-10-20' } })
    fireEvent.click(comparable)
    expect(comparable).toBeChecked()
    fireEvent.change(within(dialog).getByLabelText('Notiz (freiwillig)'), { target: { value: 'Umleitung' } })

    // Case 1: another version started on Oct 10 in a second window.
    mocks.updateSegment.mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
    mocks.fetchSegment.mockResolvedValueOnce({
      ...seg,
      state: 'st-2',
      current_version_valid_from_at: '2026-10-10T00:00:00+02:00',
    })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))

    expect(await within(dialog).findByText(/Seit dem 10\.10\.2026.*gilt eine neue Version\./)).toBeInTheDocument()
    expect(within(dialog).queryByText(/nicht mehr angekreuzt/)).toBeNull()
    expect(within(dialog).getByRole('checkbox')).not.toBeChecked()
    expect(within(dialog).getByLabelText('Gültig ab')).toHaveValue('2026-10-20')
    expect(within(dialog).getByLabelText('Notiz (freiwillig)')).toHaveValue('Umleitung')
    // Nothing is sent automatically without a new click.
    expect(mocks.updateSegment).toHaveBeenCalledTimes(1)

    // Case 2: lost response on Oct 20 and user clicks Save again -> fresh snapshot has Oct 20 start -> same day is now blocked.
    mocks.updateSegment.mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
    mocks.fetchSegment.mockResolvedValueOnce({
      ...seg,
      state: 'st-3',
      current_version_valid_from_at: '2026-10-20T00:00:00+02:00',
    })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))

    expect(await within(dialog).findByText(/Seit dem 20\.10\.2026.*gilt eine neue Version\./)).toBeInTheDocument()
    expect(within(dialog).getByText(/nach dem Beginn der aktuellen Version/)).toBeInTheDocument()
    expect(within(dialog).getByRole('button', { name: 'Speichern' })).toBeDisabled()
    expect(mocks.updateSegment).toHaveBeenCalledTimes(2)
  })

  it('keeps Save disabled in "Der Weg hat sich verändert" when conflict reload fails', async () => {
    const seg = makeSegment({ state: 'st-1', current_version_valid_from_at: '2026-10-01T00:00:00+02:00' })
    mocks.fetchSegment.mockResolvedValueOnce(seg).mockRejectedValueOnce(new Error('offline'))
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions: [makeVersion()] })
    mocks.updateSegment.mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Der Weg hat sich verändert' }))
    await screen.findByRole('checkbox')
    const dialog = screen.getByRole('dialog', { name: 'Hat sich der Weg verändert?' })

    fireEvent.change(within(dialog).getByLabelText('Gültig ab'), { target: { value: '2026-10-20' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))

    expect(await within(dialog).findByText('Der aktuelle Stand konnte nicht geladen werden.')).toBeInTheDocument()
    expect(within(dialog).getByRole('button', { name: 'Speichern' })).toBeDisabled()
    expect(within(dialog).getByRole('button', { name: 'Zurück' })).toBeEnabled()
  })

  it('shows read-only reason in edit dialog on open and on server 422 even without date field or conflict', async () => {
    const seg = makeSegment({ state: 'st-1' })
    const v1 = makeVersion({ id: 'v1', position: 1, valid_from_at: null, note: 'Alt' })
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions: [v1] })
    // Snapshot returns versions_read_only: true on open (no conflict, no date field).
    mocks.fetchSegment.mockResolvedValueOnce({ ...seg, versions_read_only: true })

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Version 1 bearbeiten' }))
    const dialog = await screen.findByRole('dialog', { name: 'Version 1 bearbeiten' })
    expect(within(dialog).queryByLabelText('Gültig ab')).toBeNull()
    expect(within(dialog).getByRole('alert')).toHaveTextContent(
      'Dieser Versionsverlauf kann derzeit nur angezeigt werden.',
    )
    expect(within(dialog).getByRole('button', { name: 'Speichern' })).toBeDisabled()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Abbrechen' }))

    // Now open editable, submit note change, and server rejects with segment_versions_read_only.
    mocks.fetchSegment.mockResolvedValueOnce(seg)
    mocks.updateSegmentVersion.mockRejectedValueOnce(new ApiError(422, '', { code: 'segment_versions_read_only' }))
    fireEvent.click(screen.getByRole('button', { name: 'Version 1 bearbeiten' }))
    const dialog2 = await screen.findByRole('dialog', { name: 'Version 1 bearbeiten' })
    fireEvent.change(within(dialog2).getByLabelText('Notiz (freiwillig)'), { target: { value: 'Neu' } })
    fireEvent.click(within(dialog2).getByRole('button', { name: 'Speichern' }))

    expect(
      await within(dialog2).findByText('Dieser Versionsverlauf kann derzeit nur angezeigt werden.'),
    ).toBeInTheDocument()
    expect(within(dialog2).getByRole('button', { name: 'Speichern' })).toBeDisabled()
  })

  it('shows previous-version hint only when a previous version exists', async () => {
    const seg = makeSegment({ state: 'st-1' })
    const v1 = makeVersion({
      id: 'v1',
      position: 1,
      valid_from_at: '2026-10-01T00:00:00+02:00',
      valid_until_at: '2026-10-15T00:00:00+02:00',
      is_current: false,
    })
    const v2 = makeVersion({ id: 'v2', position: 2, valid_from_at: '2026-10-15T00:00:00+02:00', is_current: true })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions: [v1, v2] })

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Version 1 bearbeiten' }))
    const dialog1 = await screen.findByRole('dialog', { name: 'Version 1 bearbeiten' })
    expect(within(dialog1).getByText('Betroffene Fahrten werden neu ausgewertet.')).toBeInTheDocument()
    expect(within(dialog1).queryByText(/Ende der vorherigen Version/)).toBeNull()
    fireEvent.click(within(dialog1).getByRole('button', { name: 'Abbrechen' }))

    fireEvent.click(screen.getByRole('button', { name: 'Version 2 bearbeiten' }))
    const dialog2 = await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' })
    expect(
      within(dialog2).getByText(
        'Das Ende der vorherigen Version verschiebt sich mit. Betroffene Fahrten werden neu ausgewertet.',
      ),
    ).toBeInTheDocument()
  })

  it('keeps the loaded list on background refetch error and stays hidden for non-owners with one version', async () => {
    const seg = makeSegment()
    mocks.fetchSegmentVersions
      .mockResolvedValueOnce({ state: 'st-1', sports: [], versions: [makeVersion({ id: 'v1', position: 1 })] })
      .mockRejectedValueOnce(new Error('refetch failed'))

    const { qc } = renderSection(seg, { viewerId: 'owner-1' })
    expect(await screen.findByText('Version 1')).toBeInTheDocument()

    await qc.refetchQueries({ queryKey: ['segment-versions', 'seg-1'] })
    expect(await screen.findByRole('alert')).toHaveTextContent('Versionen konnten nicht geladen werden.')
    expect(screen.getByText('Version 1')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Erneut versuchen' })).toBeInTheDocument()

    cleanup()

    // Non-owner with one version: remains hidden even when background refetch fails.
    mocks.fetchSegmentVersions
      .mockResolvedValueOnce({ sports: [], versions: [makeVersion({ id: 'v1', position: 1 })] })
      .mockRejectedValueOnce(new Error('refetch failed'))
    const nonOwner = renderSection(seg, { viewerId: 'other-user' })
    await waitFor(() => expect(mocks.fetchSegmentVersions).toHaveBeenCalledTimes(3))
    expect(screen.queryByRole('heading', { name: 'Versionen' })).toBeNull()

    await nonOwner.qc.refetchQueries({ queryKey: ['segment-versions', 'seg-1'] })
    expect(screen.queryByRole('heading', { name: 'Versionen' })).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('treats missing state as a load error and reloads when segment and versions states mismatch', async () => {
    const seg = makeSegment({ state: 'st-1' })
    const v1 = makeVersion({ id: 'v1', position: 1, valid_from_at: null, note: 'Alt' })
    // Initial section list load
    mocks.fetchSegmentVersions.mockResolvedValueOnce({ state: 'st-1', sports: [], versions: [v1] })
    // Dialog open attempt 1: versions missing state -> load error
    mocks.fetchSegment.mockResolvedValueOnce(seg)
    mocks.fetchSegmentVersions.mockResolvedValueOnce({ sports: [], versions: [v1] })

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Version 1 bearbeiten' }))
    const dialog = await screen.findByRole('dialog', { name: 'Version bearbeiten' })
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('Fehler beim Laden dieser Ansicht')

    // Retry: first pair mismatched (st-1 vs st-2), second pair matches (st-2 == st-2) -> opens form with st-2.
    mocks.fetchSegment.mockResolvedValueOnce({ ...seg, state: 'st-1' }).mockResolvedValueOnce({ ...seg, state: 'st-2' })
    mocks.fetchSegmentVersions
      .mockResolvedValueOnce({ state: 'st-2', sports: [], versions: [v1] })
      .mockResolvedValueOnce({ state: 'st-2', sports: [], versions: [v1] })
    mocks.updateSegmentVersion.mockResolvedValueOnce({ ...seg, state: 'st-3' })

    fireEvent.click(within(dialog).getByRole('button', { name: 'Erneut versuchen' }))
    const loadedDialog = await screen.findByRole('dialog', { name: 'Version 1 bearbeiten' })
    fireEvent.change(within(loadedDialog).getByLabelText('Notiz (freiwillig)'), { target: { value: 'Konsistent' } })
    fireEvent.click(within(loadedDialog).getByRole('button', { name: 'Speichern' }))

    await waitFor(() =>
      expect(mocks.updateSegmentVersion).toHaveBeenCalledWith('seg-1', 'v1', {
        state: 'st-2',
        note: 'Konsistent',
      }),
    )
  })

  it('omits valid_from_day when editing only note from a time zone where the start is not at midnight', async () => {
    vi.spyOn(taskSchedule, 'browserTimeZone').mockReturnValue('America/New_York')
    const seg = makeSegment({ state: 'st-ny' })
    // 2026-05-01T02:00:00Z is 2026-04-30 22:00 EDT (not midnight in America/New_York).
    const v2 = makeVersion({
      id: 'v2',
      position: 2,
      valid_from_at: '2026-05-01T02:00:00Z',
      note: 'Alt',
    })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-ny', sports: [], versions: [makeVersion(), v2] })
    mocks.updateSegmentVersion.mockResolvedValue({ ...seg, state: 'st-ny-2' })

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Version 2 bearbeiten' }))
    const dialog = await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' })
    expect(within(dialog).getByLabelText('Gültig ab')).toHaveValue('2026-04-30')

    fireEvent.change(within(dialog).getByLabelText('Notiz (freiwillig)'), { target: { value: 'Nur Notiz NY' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))

    await waitFor(() =>
      expect(mocks.updateSegmentVersion).toHaveBeenCalledWith('seg-1', 'v2', {
        state: 'st-ny',
        note: 'Nur Notiz NY',
      }),
    )
  })

  it('shows the remove button only when removal is allowed, shows the route sentence on from_route, and omits both otherwise', async () => {
    const seg = makeSegment({ state: 'st-1' })
    const v1 = makeVersion({
      id: 'v1',
      position: 1,
      valid_from_at: null,
      valid_until_at: '2026-10-15T00:00:00+02:00',
      is_current: false,
    })
    const v2FromRoute = makeVersion({
      id: 'v2',
      position: 2,
      valid_from_at: '2026-10-15T00:00:00+02:00',
      is_current: true,
      removal: { blocked_reason: 'from_route' },
    })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions: [v1, v2FromRoute] })

    renderSection(seg, { viewerId: 'owner-1' })

    // Older version (no removal field): neither button nor hint.
    fireEvent.click(await screen.findByRole('button', { name: 'Version 1 bearbeiten' }))
    const dialog1 = await screen.findByRole('dialog', { name: 'Version 1 bearbeiten' })
    expect(within(dialog1).queryByRole('button', { name: 'Version entfernen' })).toBeNull()
    expect(within(dialog1).queryByText(/stammt aus einer Route/)).toBeNull()
    fireEvent.click(within(dialog1).getByRole('button', { name: 'Abbrechen' }))

    // Newest version from a route: sentence instead of button.
    fireEvent.click(screen.getByRole('button', { name: 'Version 2 bearbeiten' }))
    const dialog2 = await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' })
    expect(within(dialog2).queryByRole('button', { name: 'Version entfernen' })).toBeNull()
    expect(
      within(dialog2).getByText(
        'Diese Version stammt aus einer Route. Sie lässt sich nur ändern, indem man die Route erneut veröffentlicht.',
      ),
    ).toBeInTheDocument()
  })

  it('walks through the removal confirmation with gap date, changed fields, warnings, Back preservation, state snapshot and focus handoff', async () => {
    const seg = makeSegment({ state: 'st-open', segment_type: 'lift' })
    const v1 = makeVersion({
      id: 'v1',
      position: 1,
      valid_from_at: null,
      valid_until_at: '2026-10-01T00:00:00+02:00',
      is_current: false,
    })
    const v2 = makeVersion({
      id: 'v2',
      position: 2,
      valid_from_at: '2026-10-15T00:00:00+02:00',
      is_current: true,
      comparable_with_previous: false,
      note: 'Fehlerhafte Version',
      removal: {
        changed: [
          { field: 'segment_type', concerns: 'rules', old: 'lift', new: 'standard' },
          { field: 'surface', concerns: 'way', old: 'Asphalt', new: null },
          { field: 'reversed', concerns: 'way', old: true, new: false },
          { field: 'elevation_kind', concerns: 'way', old: 'uphill', new: 'hilly' },
          { field: 'climb_type', concerns: 'way', old: 'bergfahrt', new: 'bergauf' },
          { field: 'terrain_type', concerns: 'way', old: 'lift', new: 'standard' },
        ],
      },
    })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-open', sports: [], versions: [v1, v2] })
    mocks.deleteSegmentVersion.mockResolvedValue({ ...seg, state: 'st-after', recalculation_run_id: 'run-rem-1' })

    const { qc } = renderSection(seg, { viewerId: 'owner-1' })
    const invalidateSpy = vi.spyOn(qc, 'invalidateQueries')

    const v1EditBtn = await screen.findByRole('button', { name: 'Version 1 bearbeiten' })
    const v2EditBtn = screen.getByRole('button', { name: 'Version 2 bearbeiten' })
    v2EditBtn.focus()
    fireEvent.click(v2EditBtn)

    const dialog = await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' })

    // Enter unsaved edits before opening the removal confirmation.
    fireEvent.change(within(dialog).getByLabelText('Gültig ab'), { target: { value: '2026-10-12' } })
    fireEvent.change(within(dialog).getByLabelText('Notiz (freiwillig)'), { target: { value: 'Ungespeicherte Notiz' } })

    // Background cache refresh with a newer state must not alter the snapshot state sent on DELETE.
    qc.setQueryData(['segment-versions', 'seg-1', 'owner-1', 'periods'], {
      state: 'st-background',
      sports: [],
      versions: [v1, v2],
    })

    const removeTrigger = within(dialog).getByRole('button', { name: 'Version entfernen' })
    fireEvent.click(removeTrigger)

    // Same modal switches to confirmation view; Back receives focus first.
    expect(within(dialog).getByRole('heading', { name: 'Version 2 entfernen?' })).toBeInTheDocument()
    const backBtn = within(dialog).getByRole('button', { name: 'Zurück' })
    expect(backBtn).toHaveFocus()

    // Gap before v2 (01.10.2026 < 15.10.2026): earlier date is named.
    expect(within(dialog).getByText('Seit dem 01.10.2026 gilt dann wieder Version 1.')).toBeInTheDocument()

    // Changed settings include cleared surface ("keine Angabe"), reversed direction, elevation_kind, climb_type & terrain_type.
    expect(within(dialog).getByText('Segment-Typ')).toBeInTheDocument()
    expect(within(dialog).getByText('Belag')).toBeInTheDocument()
    expect(within(dialog).getByText('keine Angabe')).toBeInTheDocument()
    expect(within(dialog).getByText('Richtung')).toBeInTheDocument()
    expect(within(dialog).getByText('Streckenrichtung')).toBeInTheDocument()
    expect(within(dialog).getByText('Gegenrichtung')).toBeInTheDocument()
    expect(within(dialog).getByText('Höhenprofil')).toBeInTheDocument()
    expect(within(dialog).getByText('Wellig')).toBeInTheDocument()
    expect(within(dialog).getByText('Anstiegstyp')).toBeInTheDocument()
    expect(within(dialog).getByText('Bergfahrt')).toBeInTheDocument()
    expect(within(dialog).getByText('Geländeart')).toBeInTheDocument()

    // Warnings for recalculation, dropped leaderboard, lost note, unsaved edits and irreversibility.
    expect(
      within(dialog).getByText(
        'Fahrten seit diesem Tag werden für alle neu ausgewertet. Bis dahin fehlen ihre Zeiten, und einzelne Zeiten können wegfallen oder dazukommen.',
      ),
    ).toBeInTheDocument()
    expect(within(dialog).getByText('Die eigene Bestenliste dieser Version entfällt.')).toBeInTheDocument()
    expect(within(dialog).getByText('Die Notiz dieser Version geht verloren.')).toBeInTheDocument()
    expect(within(dialog).getByText('Nicht gespeicherte Eingaben im Dialog verfallen.')).toBeInTheDocument()
    expect(within(dialog).getByText('Das Entfernen lässt sich nicht rückgängig machen.')).toBeInTheDocument()

    // Going back preserves unsaved edits and returns focus to the remove button.
    fireEvent.click(backBtn)
    expect(within(dialog).getByLabelText('Gültig ab')).toHaveValue('2026-10-12')
    expect(within(dialog).getByLabelText('Notiz (freiwillig)')).toHaveValue('Ungespeicherte Notiz')
    expect(within(dialog).getByRole('button', { name: 'Version entfernen' })).toHaveFocus()

    // Confirm removal: sends opening snapshot state, refreshes segment results + active-jobs, closes and focuses v1's Edit button.
    mocks.fetchSegmentVersions.mockResolvedValue({
      state: 'st-after',
      sports: [],
      versions: [makeVersion({ id: 'v1', position: 1, valid_from_at: null, valid_until_at: null, is_current: true })],
    })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Version entfernen' }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Version entfernen' }))

    await waitFor(() => expect(mocks.deleteSegmentVersion).toHaveBeenCalledWith('seg-1', 'v2', { state: 'st-open' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({
        type: 'success',
        title: 'Version entfernt',
        message: 'Aktivitäten werden neu ausgewertet. Zeiten und Bestenliste können sich noch ändern.',
      }),
    )
    expect(invalidateSpy).toHaveBeenCalledWith(expect.objectContaining({ queryKey: ['active-jobs'] }))
    expect(invalidateSpy).toHaveBeenCalledWith(expect.objectContaining({ queryKey: ['segment-versions'] }))
    expect(v1EditBtn).toHaveFocus()
  })

  it('omits optional warnings when comparable, without stored note and without unsaved edits', async () => {
    const seg = makeSegment({ state: 'st-1' })
    const v1 = makeVersion({
      id: 'v1',
      position: 1,
      valid_from_at: null,
      valid_until_at: '2026-10-15T00:00:00+02:00',
      is_current: false,
    })
    const v2 = makeVersion({
      id: 'v2',
      position: 2,
      valid_from_at: '2026-10-15T00:00:00+02:00',
      is_current: true,
      comparable_with_previous: true,
      removal: { changed: [] },
    })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions: [v1, v2] })

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Version 2 bearbeiten' }))
    const dialog = await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Version entfernen' }))

    expect(within(dialog).getByText('Seit dem 15.10.2026 gilt dann wieder Version 1.')).toBeInTheDocument()
    expect(within(dialog).queryByText('Folgende Angaben am Segment ändern sich:')).toBeNull()
    expect(within(dialog).queryByText('Die eigene Bestenliste dieser Version entfällt.')).toBeNull()
    expect(within(dialog).queryByText('Die Notiz dieser Version geht verloren.')).toBeNull()
    expect(within(dialog).queryByText('Nicht gespeicherte Eingaben im Dialog verfallen.')).toBeNull()
    expect(within(dialog).getByText('Das Entfernen lässt sich nicht rückgängig machen.')).toBeInTheDocument()
  })

  it('keeps removal disabled until a failed conflict reload succeeds and focuses the read-only response', async () => {
    const seg = makeSegment({ state: 'st-1' })
    const versions = [
      makeVersion({ id: 'v1', is_current: false, valid_until_at: '2026-10-15T00:00:00Z' }),
      makeVersion({
        id: 'v2',
        position: 2,
        valid_from_at: '2026-10-15T00:00:00Z',
        removal: { changed: [{ field: 'climb_type', concerns: 'way', old: 'bergab', new: 'bergauf' }] },
      }),
    ]
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions })
    renderSection(seg)
    fireEvent.click(await screen.findByRole('button', { name: 'Version 2 bearbeiten' }))
    const dialog = within(await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' }))
    fireEvent.change(dialog.getByLabelText('Notiz (freiwillig)'), { target: { value: 'Neu' } })
    mocks.updateSegmentVersion.mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
    mocks.fetchSegment.mockRejectedValueOnce(new Error('offline')).mockResolvedValue({ ...seg, state: 'st-2' })
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-2', sports: [], versions })
    fireEvent.click(dialog.getByRole('button', { name: 'Speichern' }))
    await dialog.findByText('Das Segment wurde inzwischen geändert')
    const remove = () => dialog.getByRole('button', { name: 'Version entfernen' })
    await dialog.findByText('Der aktuelle Stand konnte nicht geladen werden.')
    expect(remove()).toBeDisabled()
    fireEvent.click(remove())
    expect(dialog.getByRole('button', { name: 'Speichern' })).toBeDisabled()
    expect(mocks.deleteSegmentVersion).not.toHaveBeenCalled()
    fireEvent.click(dialog.getByRole('button', { name: 'Erneut versuchen' }))
    await waitFor(() => expect(remove()).toBeEnabled())
    fireEvent.click(remove())
    expect(dialog.getByText('Anstiegstyp')).toBeInTheDocument()
    expect(dialog.queryByText('Höhenprofil')).toBeNull()
    expect(dialog.queryByText(/bestätige das Entfernen noch einmal/)).toBeNull()
    expect(dialog.getByRole('button', { name: 'Zurück' })).toHaveFocus()

    mocks.deleteSegmentVersion.mockRejectedValueOnce(new ApiError(422, '', { code: 'segment_versions_read_only' }))
    fireEvent.click(remove())
    expect(await dialog.findByText('Dieser Versionsverlauf kann derzeit nur angezeigt werden.')).toHaveFocus()
    expect(dialog.queryByRole('button', { name: 'Version entfernen' })).toBeNull()
    expect(dialog.getByRole('button', { name: 'Speichern' })).toBeDisabled()
  })

  it.each([
    [2410, 2630, '2,41 km'],
    [2200, 2200, 'geändert'],
  ] as const)('keeps the course removal question after a zone prompt (%s)', async (oldLength, newLength, label) => {
    const segment = makeSegment({ state: 'st-1' })
    const previous = makeVersion({ id: 'v1', is_current: false, valid_until_at: '2026-10-15T00:00:00Z' })
    const current = makeVersion({
      id: 'v2',
      position: 2,
      valid_from_at: previous.valid_until_at,
      removal: { changed: [{ field: 'course', concerns: 'way', old: oldLength, new: newLength }] },
    })
    mocks.fetchSegment.mockResolvedValue(segment)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions: [previous, current] })
    mocks.deleteSegmentVersion.mockRejectedValue(
      new ApiError(409, '', { code: 'segment_publish_privacy_confirmation_required' }),
    )
    renderSection(segment)
    fireEvent.click(await screen.findByRole('button', { name: 'Version 2 bearbeiten' }))
    const dialog = await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' })
    const remove = () => fireEvent.click(within(dialog).getByRole('button', { name: 'Version entfernen' }))
    remove()
    expect(within(dialog).getByText('Verlauf')).toBeInTheDocument()
    expect(within(dialog).getByText(label)).toBeInTheDocument()
    if (oldLength !== newLength) expect(within(dialog).getByText('2,63 km')).toBeInTheDocument()
    remove()
    await waitFor(() => expect(mocks.openModal).toHaveBeenCalledTimes(1))
    mocks.openModal.mock.calls[0][0].buttons[0].onClick()
    expect(within(dialog).getByText(label)).toBeInTheDocument()
    remove()
    await waitFor(() => expect(mocks.openModal).toHaveBeenCalledTimes(2))
    mocks.deleteSegmentVersion.mockResolvedValueOnce(segment)
    mocks.openModal.mock.calls[1][0].buttons[1].onClick()
    await waitFor(() =>
      expect(mocks.deleteSegmentVersion).toHaveBeenLastCalledWith('seg-1', 'v2', {
        state: 'st-1',
        privacy_zone_confirmed: true,
      }),
    )
  })

  it('handles 409 segment_changed during removal by reloading and requiring a new confirmation, and reports a vanished version', async () => {
    const seg = makeSegment({ state: 'st-1' })
    const v1 = makeVersion({
      id: 'v1',
      position: 1,
      valid_from_at: null,
      valid_until_at: '2026-10-15T00:00:00+02:00',
      is_current: false,
    })
    const v2 = makeVersion({
      id: 'v2',
      position: 2,
      valid_from_at: '2026-10-15T00:00:00+02:00',
      is_current: true,
      removal: { changed: [{ field: 'surface', concerns: 'way', old: 'Asphalt', new: null }] },
    })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions: [v1, v2] })

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Version 2 bearbeiten' }))
    const dialog = await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Version entfernen' }))

    // Conflict 1: version still exists with updated state & changed fields -> stays open, reloads, no auto-retry.
    const v2Fresh = makeVersion({
      ...v2,
      removal: { changed: [{ field: 'surface', concerns: 'way', old: 'Pflaster', new: null }] },
    })
    mocks.deleteSegmentVersion.mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
    mocks.fetchSegment.mockResolvedValue({ ...seg, state: 'st-2' })
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-2', sports: [], versions: [v1, v2Fresh] })

    fireEvent.click(within(dialog).getByRole('button', { name: 'Version entfernen' }))
    expect(await within(dialog).findByText('Das Segment wurde inzwischen geändert')).toBeInTheDocument()
    expect(
      within(dialog).getByText(
        'Der aktuelle Stand wurde geladen. Prüfe die Angaben und bestätige das Entfernen noch einmal.',
      ),
    ).toBeInTheDocument()
    expect(within(dialog).getByText('Pflaster')).toBeInTheDocument()
    expect(mocks.deleteSegmentVersion).toHaveBeenCalledTimes(1)
    expect(mocks.addToast).not.toHaveBeenCalled()

    // Conflict 2: another session already removed v2 -> exits confirm view and shows missingVersion notice.
    mocks.deleteSegmentVersion.mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
    mocks.fetchSegment.mockResolvedValue({ ...seg, state: 'st-3' })
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-3', sports: [], versions: [v1] })

    fireEvent.click(within(dialog).getByRole('button', { name: 'Version entfernen' }))
    await waitFor(() => expect(mocks.deleteSegmentVersion).toHaveBeenLastCalledWith('seg-1', 'v2', { state: 'st-2' }))
    expect(await within(dialog).findByText('Diese Version gibt es nicht mehr.')).toBeInTheDocument()
    expect(within(dialog).getByRole('alert')).toHaveFocus()
    expect(within(dialog).getByRole('button', { name: 'Schließen' })).toBeInTheDocument()
    expect(mocks.addToast).not.toHaveBeenCalled()
  })

  it('exits removal confirmation when a conflict reload shows the version is no longer newest', async () => {
    const seg = makeSegment({ state: 'st-1' })
    const v1 = makeVersion({
      id: 'v1',
      position: 1,
      valid_from_at: null,
      valid_until_at: '2026-10-15T00:00:00+02:00',
      is_current: false,
    })
    const v2 = makeVersion({
      id: 'v2',
      position: 2,
      valid_from_at: '2026-10-15T00:00:00+02:00',
      is_current: true,
      removal: { changed: [] },
    })
    const v3 = makeVersion({
      id: 'v3',
      position: 3,
      valid_from_at: '2026-10-20T00:00:00+02:00',
      is_current: true,
      removal: { changed: [] },
    })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions: [v1, v2] })

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Version 2 bearbeiten' }))
    const dialog = await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Version entfernen' }))

    mocks.deleteSegmentVersion.mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
    mocks.fetchSegment.mockResolvedValue({ ...seg, state: 'st-2' })
    mocks.fetchSegmentVersions.mockResolvedValue({
      state: 'st-2',
      sports: [],
      versions: [
        v1,
        makeVersion({
          ...v2,
          valid_until_at: '2026-10-20T00:00:00+02:00',
          is_current: false,
          removal: undefined,
        }),
        v3,
      ],
    })

    fireEvent.click(within(dialog).getByRole('button', { name: 'Version entfernen' }))
    expect(await within(dialog).findByRole('heading', { name: 'Version 2 bearbeiten' })).toBeInTheDocument()
    expect(within(dialog).getByText('Das Segment wurde inzwischen geändert')).toBeInTheDocument()
    expect(within(dialog).getByRole('alert')).toHaveFocus()
    expect(within(dialog).queryByRole('button', { name: 'Version entfernen' })).toBeNull()
  })

  it('shows server error alerts on failed removal without closing or toasting success', async () => {
    const seg = makeSegment({ state: 'st-1' })
    const v1 = makeVersion({
      id: 'v1',
      position: 1,
      valid_from_at: null,
      valid_until_at: '2026-10-15T00:00:00+02:00',
      is_current: false,
    })
    const v2 = makeVersion({
      id: 'v2',
      position: 2,
      valid_from_at: '2026-10-15T00:00:00+02:00',
      is_current: true,
      removal: { changed: [] },
    })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.fetchSegmentVersions.mockResolvedValue({ state: 'st-1', sports: [], versions: [v1, v2] })
    mocks.deleteSegmentVersion.mockRejectedValueOnce(
      new ApiError(422, '', { code: 'segment_version_not_removable', reason: 'not_newest' }),
    )

    renderSection(seg, { viewerId: 'owner-1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Version 2 bearbeiten' }))
    const dialog = await screen.findByRole('dialog', { name: 'Version 2 bearbeiten' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Version entfernen' }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Version entfernen' }))

    expect(await within(dialog).findByRole('alert')).toHaveTextContent('Nur die neueste Version lässt sich entfernen.')
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(mocks.addToast).not.toHaveBeenCalled()
  })
})
