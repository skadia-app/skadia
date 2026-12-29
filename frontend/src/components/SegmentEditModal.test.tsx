import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import * as taskSchedule from '@/lib/taskSchedule'
import { ApiError } from '@/api/client'
import SegmentEditModal from './SegmentEditModal'
import type { Segment } from '@/api/segments'
import { segmentPredicatesForSelection } from '@/lib/segmentProjection'
import { SEGMENT_RESULT_QUERY_KEYS } from '@/lib/valueCheckInvalidation'

const mocks = vi.hoisted(() => ({
  fetchSegment: vi.fn(),
  updateSegment: vi.fn(),
  publishSegment: vi.fn(),
  reverseSegment: vi.fn(),
  getMe: vi.fn(),
  openModal: vi.fn(),
  addToast: vi.fn(),
  clearGroup: vi.fn(),
}))

vi.mock('@/api/segments', async () => {
  const actual = await vi.importActual<typeof import('@/api/segments')>('@/api/segments')
  return {
    ...actual,
    fetchSegment: mocks.fetchSegment,
    updateSegment: mocks.updateSegment,
    publishSegment: mocks.publishSegment,
    reverseSegment: mocks.reverseSegment,
  }
})

vi.mock('@/api/auth', () => ({
  getMe: mocks.getMe,
}))

vi.mock('@/lib/modal', () => ({
  useModal: () => ({ openModal: mocks.openModal }),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast, clearGroup: mocks.clearGroup }),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({
    data: {
      features: {
        segment_publish: { configured: true, available: true },
      },
    },
  }),
}))

vi.mock('./segment-editor/MapPreview', () => ({
  MapPreview: () => <div data-testid="map-preview" />,
}))

vi.mock('./target-objects/VisibilityAccessField', () => ({
  default: ({
    options,
    onChange,
  }: {
    options?: string[]
    onChange: (next: { visibility: string; access_scope_id?: string | null }) => void
  }) => (
    <>
      <select aria-label="Sichtbarkeit" />
      <output aria-label="Auswahl">{options?.join(' ') ?? 'alle'}</output>
      <button type="button" onClick={() => onChange({ visibility: 'public', access_scope_id: null })}>
        Öffentlich wählen
      </button>
      <button type="button" onClick={() => onChange({ visibility: 'private', access_scope_id: null })}>
        Privat wählen
      </button>
      <button type="button" onClick={() => onChange({ visibility: 'shared', access_scope_id: 'scope-1' })}>
        Geteilt wählen
      </button>
    </>
  ),
}))

function segmentFixture(overrides: Partial<Segment> = {}): Segment {
  return {
    id: 'seg-1',
    state: 'initial-state',
    name: 'Privates Segment',
    sport_group: 'bike',
    segment_type: 'standard',
    segment_type_meta: {},
    effort_count: 0,
    athlete_count: 0,
    ridden_count: 0,
    is_favorite: false,
    visibility: 'private',
    created_by: 'user-1',
    created_at: '2026-05-22T00:00:00Z',
    bidirectional: true,
    ...overrides,
  }
}

function renderModal(segment: Segment = segmentFixture(), focusVisibility = false) {
  mocks.fetchSegment.mockResolvedValue(segment)
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  const onClose = vi.fn(() => view.unmount())
  const view = render(
    <QueryClientProvider client={queryClient}>
      <SegmentEditModal segment={segment} onClose={onClose} focusVisibility={focusVisibility} />
    </QueryClientProvider>,
  )
  return onClose
}

describe('SegmentEditModal', () => {
  beforeEach(() => {
    mocks.fetchSegment.mockReset()
    mocks.updateSegment.mockReset()
    mocks.publishSegment.mockReset()
    mocks.reverseSegment.mockReset()
    mocks.getMe.mockReset()
    mocks.openModal.mockReset()
    mocks.addToast.mockReset()
    mocks.clearGroup.mockReset()
    mocks.getMe.mockResolvedValue({ user_id: 'user-1', is_admin: false })
  })

  it('starts at the visibility on request', async () => {
    renderModal(segmentFixture(), true)
    expect(await screen.findByRole('combobox', { name: 'Sichtbarkeit' })).toHaveFocus()
  })

  it('marks checkpoint controls immutable and saves only changed metadata', async () => {
    mocks.updateSegment.mockResolvedValueOnce(segmentFixture({ course_kind: 'checkpoint_sequence' }))
    renderModal(segmentFixture({ course_kind: 'checkpoint_sequence', controls: [] }))

    expect(await screen.findByText('Checkpoint-Geometrie ist hier nicht bearbeitbar.')).toBeInTheDocument()
    expect(screen.queryByText('Segment-Typ')).not.toBeInTheDocument()
    expect(screen.queryByText('Bidirektionales Matching')).not.toBeInTheDocument()
    expect(screen.queryByText('Erlaubte Sportarten')).not.toBeInTheDocument()

    fireEvent.change(screen.getByDisplayValue('Privates Segment'), {
      target: { value: 'Neuer Name' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    await waitFor(() => {
      expect(mocks.updateSegment).toHaveBeenCalledWith('seg-1', {
        name: 'Neuer Name',
      })
    })
  })

  it('offers no change between lap courses and other types', async () => {
    const offered = () => screen.getAllByRole('radio').map(pill => pill.textContent)
    const close = renderModal(segmentFixture({ segment_type: 'lap' }))
    await waitFor(() => expect(offered()).toEqual(['Rundkurs']))
    close()
    renderModal()
    await waitFor(() => expect(offered()).toContain('Standard'))
    expect(offered()).not.toContain('Rundkurs')
  })

  it('sends only changed fields', async () => {
    mocks.updateSegment.mockResolvedValue(segmentFixture())
    renderModal(
      segmentFixture({
        visibility: 'public',
        description: 'Alt',
        segment_type: 'trail',
        segment_type_meta: { surface: 'gravel' },
        climb_type: 'bergauf',
        bidirectional: false,
      }),
    )

    fireEvent.change(await screen.findByDisplayValue('Alt'), {
      target: { value: '' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    await waitFor(() => {
      expect(mocks.updateSegment).toHaveBeenCalledWith('seg-1', {
        description: '',
      })
    })
  })

  it.each(['standard', 'lift'])('withdraws a shared segment of type %s without a new version', async segment_type => {
    mocks.updateSegment.mockResolvedValue(segmentFixture())
    renderModal(segmentFixture({ segment_type, visibility: 'shared', access_scope_id: 'scope-1' }))

    fireEvent.click(await screen.findByRole('button', { name: 'Privat wählen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    await waitFor(() => {
      expect(mocks.updateSegment).toHaveBeenCalledWith('seg-1', {
        state: 'initial-state',
        visibility: 'private',
        access_scope_id: null,
      })
    })
  })

  it('closes without a request when nothing changed, also with unknown type and climb tokens', async () => {
    const onClose = renderModal(
      segmentFixture({
        segment_type: 'mystery_type',
        climb_type: 'mystery_climb',
      }),
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Speichern' }))

    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(mocks.updateSegment).not.toHaveBeenCalled()
  })

  const privacyConflict = () => new ApiError(409, '', { title: 'Privacy Confirmation Required' })
  const latestModal = async (title: string) =>
    waitFor(() => {
      const latest = mocks.openModal.mock.calls.at(-1)?.[0]
      expect(latest?.title).toBe(title)
      return latest as { message: string; buttons: { label: string; onClick: () => void }[] }
    })
  const press = (modal: { buttons: { label: string; onClick: () => void }[] }, label: string) => {
    const button = modal.buttons.find(b => b.label === label)
    expect(button).toBeDefined()
    act(() => button?.onClick())
  }

  it('asks before sharing a segment in a privacy zone and repeats the request confirmed', async () => {
    mocks.updateSegment.mockRejectedValueOnce(privacyConflict()).mockResolvedValueOnce(segmentFixture())
    const onClose = renderModal()

    fireEvent.click(await screen.findByRole('button', { name: 'Geteilt wählen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    const modal = await latestModal('In einer privaten Zone')
    expect(modal.message).toContain('privaten Zonen')
    expect(screen.queryByText(/Fehler beim Speichern/)).not.toBeInTheDocument()
    press(modal, 'Trotzdem freigeben')

    await waitFor(() => expect(onClose).toHaveBeenCalled())
    const access = { state: 'initial-state', visibility: 'shared', access_scope_id: 'scope-1' }
    expect(mocks.updateSegment.mock.calls).toEqual([
      ['seg-1', access],
      ['seg-1', { ...access, privacy_zone_confirmed: true }],
    ])
  })

  it('lets admins only withdraw segments of others', async () => {
    renderModal(segmentFixture({ visibility: 'public' }))
    await waitFor(() => expect(screen.getByLabelText('Auswahl')).toHaveTextContent('alle'))
    cleanup()

    mocks.getMe.mockResolvedValue({ user_id: 'admin-1', is_admin: true })
    renderModal(segmentFixture({ visibility: 'public' }))
    await waitFor(() => expect(screen.getByLabelText('Auswahl')).toHaveTextContent('private public'))
  })

  it('saves other changes, closes and then publishes a shared segment', async () => {
    mocks.updateSegment.mockResolvedValue(segmentFixture())
    mocks.publishSegment.mockRejectedValueOnce(privacyConflict()).mockResolvedValueOnce({ status: 'queued' })
    const onClose = renderModal(segmentFixture({ visibility: 'shared', access_scope_id: 'scope-1' }))

    fireEvent.change(await screen.findByDisplayValue('Privates Segment'), { target: { value: 'Neuer Name' } })
    fireEvent.click(screen.getByRole('button', { name: 'Öffentlich wählen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    const publishQuestion = await latestModal('Segment veröffentlichen?')
    expect(onClose).toHaveBeenCalledOnce()
    expect(mocks.addToast).toHaveBeenLastCalledWith({ type: 'success', title: 'Segment aktualisiert' })
    expect(mocks.publishSegment).not.toHaveBeenCalled()

    press(publishQuestion, 'Veröffentlichen')
    press(await latestModal('In einer privaten Zone'), 'Trotzdem freigeben')

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenLastCalledWith(expect.objectContaining({ title: 'Segment veröffentlicht' })),
    )
    expect(mocks.updateSegment.mock.calls).toEqual([['seg-1', { name: 'Neuer Name' }]])
    expect(mocks.publishSegment.mock.calls).toEqual([['seg-1'], ['seg-1', { privacyZoneConfirmed: true }]])
  })

  it('cannot be cancelled while saving', async () => {
    let saved: (segment: Segment) => void = () => {}
    mocks.updateSegment.mockReturnValueOnce(new Promise<Segment>(resolve => (saved = resolve)))
    const onClose = renderModal()

    fireEvent.change(await screen.findByDisplayValue('Privates Segment'), { target: { value: 'Neuer Name' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Abbrechen' })).toBeDisabled())
    fireEvent.keyDown(screen.getByDisplayValue('Neuer Name'), { key: 'Escape' })
    expect(onClose).not.toHaveBeenCalled()

    act(() => saved(segmentFixture()))
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
  })

  it('publishes without saving when only the visibility changed', async () => {
    mocks.publishSegment.mockResolvedValueOnce({ status: 'queued' })
    renderModal()

    fireEvent.click(await screen.findByRole('button', { name: 'Öffentlich wählen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    press(await latestModal('Segment veröffentlichen?'), 'Veröffentlichen')

    await waitFor(() => expect(mocks.publishSegment).toHaveBeenCalledWith('seg-1'))
    expect(mocks.updateSegment).not.toHaveBeenCalled()
  })

  it('stays open and does not publish when the other changes are rejected', async () => {
    mocks.updateSegment.mockRejectedValueOnce(new ApiError(422, '', { detail: 'nicht erlaubt' }))
    const onClose = renderModal()

    fireEvent.change(await screen.findByDisplayValue('Privates Segment'), { target: { value: 'Neuer Name' } })
    fireEvent.click(screen.getByRole('button', { name: 'Öffentlich wählen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(await screen.findByText(/nicht erlaubt/)).toBeInTheDocument()
    expect(onClose).not.toHaveBeenCalled()
    expect(mocks.openModal).not.toHaveBeenCalled()
  })

  it('renames a standard segment with a surface without touching its details', async () => {
    mocks.updateSegment.mockResolvedValue(segmentFixture())
    renderModal(segmentFixture({ visibility: 'public', segment_type_meta: { surface: 'Asphalt' } }))

    fireEvent.change(await screen.findByDisplayValue('Privates Segment'), { target: { value: 'Neuer Name' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    await waitFor(() => expect(mocks.updateSegment).toHaveBeenCalledWith('seg-1', { name: 'Neuer Name' }))
  })

  const wayOnly = [{ field: 'surface', concerns: 'way', old: 'Asphalt', new: 'Naturweg' }]
  const rulesOnly = [{ field: 'bidirectional', concerns: 'rules', old: true, new: false }]
  const changeConflict = (
    changed: unknown[],
    opts: {
      versions?: number
      comparable_default?: boolean
      current_version_valid_from_at?: string | null
      state?: string
      versions_read_only?: boolean
    } = {},
  ) =>
    new ApiError(409, '', {
      code: 'segment_change_kind_required',
      changed,
      versions: opts.versions ?? 1,
      state: opts.state ?? 'initial-state',
      comparable_default: opts.comparable_default ?? false,
      current_version_valid_from_at: opts.current_version_valid_from_at ?? null,
      versions_read_only: opts.versions_read_only ?? false,
    })
  const save = () => fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
  const direction = () => screen.getByRole('checkbox', { name: 'In beide Richtungen matchen' })
  const toggleDirection = async () => {
    await waitFor(() => expect(direction()).toBeEnabled())
    fireEvent.click(direction())
  }

  it('fits the change sheet to the keyboard but leaves pinch zoom alone', async () => {
    const viewport = Object.assign(new EventTarget(), { scale: 1, height: 300, offsetTop: 10 })
    vi.stubGlobal('visualViewport', viewport)
    try {
      mocks.updateSegment.mockRejectedValueOnce(changeConflict(wayOnly))
      renderModal()
      fireEvent.change(await screen.findByDisplayValue('Privates Segment'), { target: { value: 'Neuer Name' } })
      save()
      const question = await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' })
      const panel = within(question).getByRole('button', { name: 'Zurück' }).parentElement!
      expect(panel.style.maxHeight).toBe('300px')
      expect(panel.style.marginBottom).toBe(window.innerHeight - 310 + 'px')
      viewport.scale = 2
      viewport.height = 150
      viewport.dispatchEvent(new Event('resize'))
      expect(panel.style.maxHeight).toBe('')
      expect(panel.style.marginBottom).toBe('')
      viewport.scale = 1
      viewport.dispatchEvent(new Event('scroll'))
      expect(panel.style.maxHeight).toBe('150px')
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('asks whether the path changed with nothing preselected, supports date/comparable/note, and submits correction or changed_since', async () => {
    // 1. Correction path
    mocks.updateSegment.mockRejectedValueOnce(changeConflict(wayOnly)).mockResolvedValueOnce(segmentFixture())
    const onClose1 = renderModal()
    fireEvent.change(await screen.findByDisplayValue('Privates Segment'), { target: { value: 'Neuer Name' } })
    save()

    const q1 = await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' })
    expect(q1).toHaveTextContent('BelagAsphalt → wird zuNaturweg')
    expect(within(q1).getByRole('button', { name: 'Zurück' })).toHaveFocus()
    const saveBtn1 = within(q1).getByRole('button', { name: 'Speichern' })
    within(q1).getByLabelText('Gültig ab').focus()
    within(q1).getByLabelText('Notiz (freiwillig)').focus()
    expect(within(q1).queryByRole('radio', { checked: true })).toBeNull()
    expect(saveBtn1).toBeDisabled()
    expect(within(q1).getByRole('checkbox', { name: /Zeiten bleiben vergleichbar/ })).not.toBeChecked()
    expect(q1).toHaveTextContent('Belag wird berichtigt. Zeiten und Bestenliste bleiben, wie sie sind.')

    fireEvent.click(within(q1).getByRole('radio', { name: /Nein, die Angabe war falsch/ }))
    expect(saveBtn1).toBeEnabled()
    fireEvent.click(saveBtn1)

    await waitFor(() => expect(onClose1).toHaveBeenCalled())
    expect(mocks.updateSegment.mock.calls[0]).toEqual(['seg-1', { name: 'Neuer Name' }])
    expect(mocks.updateSegment.mock.calls[1]).toEqual([
      'seg-1',
      { state: 'initial-state', name: 'Neuer Name', version_change: { kind: 'correction' } },
    ])
    cleanup()

    // 2. Changed-since path with date, comparable checked, and trimmed note
    mocks.updateSegment.mockReset()
    mocks.updateSegment.mockRejectedValueOnce(changeConflict(wayOnly)).mockResolvedValueOnce(segmentFixture())
    const onClose2 = renderModal()
    fireEvent.change(await screen.findByDisplayValue('Privates Segment'), { target: { value: 'Neuer Name' } })
    save()

    const q2 = await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' })
    fireEvent.change(within(q2).getByLabelText('Gültig ab'), { target: { value: '2026-10-15' } })
    fireEvent.click(within(q2).getByRole('checkbox', { name: /Zeiten bleiben vergleichbar/ }))
    fireEvent.change(within(q2).getByLabelText('Notiz (freiwillig)'), { target: { value: '  Neu asphaltiert  ' } })
    fireEvent.click(within(q2).getByRole('button', { name: 'Speichern' }))

    await waitFor(() => expect(onClose2).toHaveBeenCalled())
    expect(mocks.updateSegment.mock.calls[1]).toEqual([
      'seg-1',
      {
        state: 'initial-state',
        name: 'Neuer Name',
        version_change: {
          kind: 'changed_since',
          valid_from_day: '2026-10-15',
          time_zone: expect.any(String),
          comparable: true,
          note: 'Neu asphaltiert',
        },
      },
    ])
  })

  it('does not list the sports when all of them count for the old and the new type', async () => {
    const all = (type: 'standard' | 'wintersport') => segmentPredicatesForSelection(type, null)
    mocks.updateSegment.mockRejectedValueOnce(
      changeConflict(
        [
          { field: 'segment_type', concerns: 'rules', old: 'wintersport', new: 'standard' },
          { field: 'allowed_predicates', concerns: 'rules', old: all('wintersport'), new: all('standard') },
        ],
        { comparable_default: true },
      ),
    )
    renderModal(segmentFixture({ segment_type: 'wintersport' }))
    await toggleDirection()
    save()
    const question = await screen.findByRole('dialog', { name: 'Ab wann gilt das?' })
    expect(question).toHaveTextContent('Wintersport → wird zuStandard')
    expect(question).not.toHaveTextContent('Erlaubte Sportarten')
    expect(within(question).getByRole('checkbox', { name: /Zeiten bleiben vergleichbar/ })).toBeChecked()
  })

  it('names the current version start on multi-version corrections and keeps form and question inputs across Back', async () => {
    const startMidnight = new Date(2026, 11, 1, 0, 0, 0, 0).toISOString()
    mocks.updateSegment
      .mockRejectedValueOnce(
        changeConflict(rulesOnly, {
          versions: 2,
          comparable_default: true,
          current_version_valid_from_at: startMidnight,
        }),
      )
      .mockRejectedValueOnce(
        changeConflict(rulesOnly, {
          versions: 2,
          comparable_default: true,
          current_version_valid_from_at: null,
        }),
      )
    const onClose = renderModal()
    await toggleDirection()
    save()

    const question = await screen.findByRole('dialog', { name: 'Ab wann gilt das?' })
    expect(question).toHaveTextContent('Ja → wird zuNein')
    expect(question).toHaveTextContent('In der Version seit 01.12.2026 war es falsch eingestellt')
    fireEvent.change(within(question).getByLabelText('Gültig ab'), { target: { value: '2026-12-05' } })
    fireEvent.change(within(question).getByLabelText('Notiz (freiwillig)'), { target: { value: 'Meine Notiz' } })
    fireEvent.click(within(question).getByRole('button', { name: 'Zurück' }))

    expect(screen.queryByRole('dialog', { name: 'Ab wann gilt das?' })).not.toBeInTheDocument()
    expect(direction()).not.toBeChecked()
    expect(screen.queryByText(/Fehler beim Speichern/)).not.toBeInTheDocument()
    expect(onClose).not.toHaveBeenCalled()

    // Re-opening preserves the question inputs and shows "von Anfang an" when current version has no start
    save()
    const question2 = await screen.findByRole('dialog', { name: 'Ab wann gilt das?' })
    expect(question2).toHaveTextContent('In der Version von Anfang an war es falsch eingestellt')
    expect(within(question2).getByLabelText('Gültig ab')).toHaveValue('2026-12-05')
    expect(within(question2).getByLabelText('Notiz (freiwillig)')).toHaveValue('Meine Notiz')
  })

  it('says how to answer differently for the way and the rules', async () => {
    mocks.updateSegment.mockRejectedValueOnce(
      changeConflict([
        { field: 'segment_type', concerns: 'rules', old: 'standard', new: 'trail' },
        { field: 'allowed_predicates', concerns: 'rules', old: null, new: [{ sport: 'cycling' }] },
        { field: 'mtb_scale', concerns: 'way', old: null, new: 'S2' },
      ]),
    )
    renderModal()
    await toggleDirection()
    save()

    const question = await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' })
    expect(question).toHaveTextContent('Segment-TypStandard → wird zuTrail')
    expect(question).toHaveTextContent('Erlaubte Sportartenohne Einschränkung → ')
    expect(question).toHaveTextContent('MTB-Skalakeine Angabe → wird zuS2')
    expect(question).toHaveTextContent(
      'Wenn beides Verschiedenes bedeutet, geh zurück und speichere es nacheinander, die Berichtigung zuerst.',
    )
  })

  it('asks about the change and then about the zone, and the last request carries both answers', async () => {
    mocks.updateSegment
      .mockRejectedValueOnce(changeConflict(rulesOnly, { comparable_default: true }))
      .mockRejectedValueOnce(privacyConflict())
      .mockResolvedValueOnce({ ...segmentFixture(), recalculation_run_id: 'run-1' })
    renderModal()
    await toggleDirection()
    fireEvent.click(screen.getByRole('button', { name: 'Geteilt wählen' }))
    save()
    const question = await screen.findByRole('dialog', { name: 'Ab wann gilt das?' })
    fireEvent.click(within(question).getByRole('radio', { name: /War falsch eingestellt/ }))
    fireEvent.click(within(question).getByRole('button', { name: 'Speichern' }))
    press(await latestModal('In einer privaten Zone'), 'Trotzdem freigeben')

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ message: expect.stringContaining('neu ausgewertet') }),
      ),
    )
    expect(mocks.updateSegment).toHaveBeenLastCalledWith('seg-1', {
      state: 'initial-state',
      visibility: 'shared',
      access_scope_id: 'scope-1',
      bidirectional: false,
      version_change: { kind: 'correction' },
      privacy_zone_confirmed: true,
    })
  })

  it('opens the date question without correction option when "Der Weg hat sich verändert" is checked', async () => {
    mocks.updateSegment.mockResolvedValue(segmentFixture())
    const onClose = renderModal()
    await waitFor(() => expect(direction()).toBeEnabled())
    fireEvent.click(screen.getByRole('checkbox', { name: /Der Weg hat sich verändert/ }))
    save()

    expect(mocks.updateSegment).not.toHaveBeenCalled()
    const question = await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' })
    expect(within(question).queryByRole('radio')).not.toBeInTheDocument()
    expect(within(question).getByRole('checkbox', { name: /Zeiten bleiben vergleichbar/ })).not.toBeChecked()
    fireEvent.change(within(question).getByLabelText('Gültig ab'), { target: { value: '2026-10-12' } })
    fireEvent.click(within(question).getByRole('button', { name: 'Speichern' }))

    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(mocks.updateSegment).toHaveBeenCalledWith('seg-1', {
      state: 'initial-state',
      version_change: {
        kind: 'changed_since',
        valid_from_day: '2026-10-12',
        time_zone: expect.any(String),
        comparable: false,
      },
    })
  })

  it('blocks new versions before saving when the current version started today, or on future/too-early dates and long notes', async () => {
    const todayIso = new Date().toISOString()
    mocks.updateSegment.mockRejectedValueOnce(
      changeConflict(wayOnly, { versions: 2, current_version_valid_from_at: todayIso }),
    )
    renderModal(segmentFixture({ current_version_valid_from_at: todayIso }))
    await waitFor(() => expect(direction()).toBeEnabled())

    // Checkbox in edit modal is disabled with explanation when current version started today
    const newVersionBox = screen.getByRole('checkbox', { name: /Der Weg hat sich verändert/ })
    expect(newVersionBox).toBeDisabled()
    expect(screen.getByText(/Die aktuelle Version hat heute begonnen/)).toBeInTheDocument()

    // Trigger question via save: Option 1 is disabled, Option 2 (correction) stays enabled
    fireEvent.change(screen.getByDisplayValue('Privates Segment'), { target: { value: 'Geändert' } })
    save()
    const qToday = await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' })
    expect(within(qToday).getByLabelText('Gültig ab')).toBeDisabled()
    expect(within(qToday).getByText(/Eine weitere Version ab heute ist nicht möglich/)).toBeInTheDocument()
    expect(within(qToday).getByRole('radio', { name: /Nein, in der Version seit/ })).toBeEnabled()
    cleanup()

    // Too-early date, future date, and >500 char note are rejected before saving
    mocks.updateSegment.mockReset()
    const prevStart = new Date(2026, 9, 10, 0, 0, 0, 0).toISOString()
    mocks.updateSegment.mockRejectedValueOnce(
      changeConflict(wayOnly, { versions: 2, current_version_valid_from_at: prevStart }),
    )
    renderModal(segmentFixture({ current_version_valid_from_at: prevStart }))
    fireEvent.change(await screen.findByDisplayValue('Privates Segment'), { target: { value: 'Geändert' } })
    save()

    const q = await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' })
    const dateInput = within(q).getByLabelText('Gültig ab')
    const saveBtn = within(q).getByRole('button', { name: 'Speichern' })

    // Too early (same day as previous start)
    fireEvent.change(dateInput, { target: { value: '2026-10-10' } })
    expect(within(q).getByRole('alert')).toHaveTextContent(/Zwischen zwei ältere Versionen lässt sich keine einfügen/)
    expect(saveBtn).toBeDisabled()

    // Future date
    fireEvent.change(dateInput, { target: { value: '2099-01-01' } })
    expect(within(q).getByRole('alert')).toHaveTextContent('Der Tag darf nicht in der Zukunft liegen.')
    expect(saveBtn).toBeDisabled()

    // Valid date + overly long note (>500 chars)
    fireEvent.change(dateInput, { target: { value: '2026-10-15' } })
    expect(saveBtn).toBeEnabled()
    fireEvent.change(within(q).getByLabelText('Notiz (freiwillig)'), { target: { value: 'a'.repeat(501) } })
    expect(within(q).getByRole('alert')).toHaveTextContent('Die Notiz darf höchstens 500 Zeichen lang sein.')
    expect(saveBtn).toBeDisabled()
  })

  it('keeps the question open with all inputs when the server rejects the start date with 422', async () => {
    mocks.updateSegment
      .mockRejectedValueOnce(changeConflict(wayOnly))
      .mockRejectedValueOnce(
        new ApiError(422, '', { code: 'segment_version_start_invalid', reason: 'not_after_previous' }),
      )
    renderModal()
    fireEvent.change(await screen.findByDisplayValue('Privates Segment'), { target: { value: 'Geändert' } })
    save()

    const q = await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' })
    fireEvent.change(within(q).getByLabelText('Gültig ab'), { target: { value: '2026-10-15' } })
    fireEvent.change(within(q).getByLabelText('Notiz (freiwillig)'), { target: { value: 'Wichtige Notiz' } })
    fireEvent.click(within(q).getByRole('button', { name: 'Speichern' }))

    expect(await within(q).findByRole('alert')).toHaveTextContent(/nach dem Beginn der aktuellen Version/)
    expect(within(q).getByLabelText('Gültig ab')).toHaveAttribute('aria-invalid', 'true')
    expect(within(q).getByLabelText('Gültig ab')).toHaveValue('2026-10-15')
    expect(within(q).getByLabelText('Notiz (freiwillig)')).toHaveValue('Wichtige Notiz')
    expect(within(q).getByRole('button', { name: 'Speichern' })).toBeDisabled()
    fireEvent.change(within(q).getByLabelText('Gültig ab'), { target: { value: '2026-10-16' } })
    expect(within(q).getByRole('button', { name: 'Speichern' })).toBeEnabled()
    expect(mocks.addToast).not.toHaveBeenCalled()
  })

  it('reloads fresh values on 409 segment_changed, keeps user-edited fields including name, discards question/zone answers, and never shows saved toast', async () => {
    // 1. Conflict on direct save: user edits name & bidirectional, remote edited description & mtb_scale
    const initial = segmentFixture({
      state: 'state-1',
      name: 'Alt',
      description: 'Alt-Text',
      segment_type: 'trail',
      segment_type_meta: { surface: 'Schotter' },
    })
    const fresh = segmentFixture({
      state: 'state-2',
      name: 'Alt',
      description: 'Remote-Text',
      segment_type: 'trail',
      segment_type_meta: { surface: 'Schotter', mtb_scale: 'S2' },
    })
    mocks.fetchSegment.mockResolvedValueOnce(initial).mockResolvedValueOnce(fresh)
    mocks.updateSegment
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
      .mockResolvedValueOnce(fresh)

    const onClose = vi.fn()
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })
    const view = render(
      <QueryClientProvider client={queryClient}>
        <SegmentEditModal segment={initial} onClose={onClose} />
      </QueryClientProvider>,
    )

    fireEvent.change(await screen.findByDisplayValue('Alt'), { target: { value: 'Mein Name' } })
    await toggleDirection()
    save()

    expect(await screen.findByText('Das Segment wurde inzwischen geändert')).toBeInTheDocument()
    // User's own edits survive, untouched remote edits are adopted, no "saved" toast shown
    await waitFor(() => expect(screen.getByDisplayValue('Remote-Text')).toBeInTheDocument())
    expect(screen.getByDisplayValue('Mein Name')).toBeInTheDocument()
    expect(direction()).not.toBeChecked()
    expect(mocks.addToast).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()

    // Saving again sends user's edits with the reloaded state (preserving remote description & mtb_scale)
    save()
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
    expect(mocks.updateSegment).toHaveBeenLastCalledWith('seg-1', {
      state: 'state-2',
      name: 'Mein Name',
      bidirectional: false,
    })
    view.unmount()

    // 2. Conflict while answering the question: closes question, discards answer, keeps name
    mocks.fetchSegment.mockReset()
    mocks.updateSegment.mockReset()
    mocks.addToast.mockReset()
    const fresh2 = {
      ...initial,
      state: 'state-3',
      name: 'Von anderem Fenster',
      description: 'Neu geladen',
      segment_type_meta: { surface: 'Naturweg' },
    }
    mocks.fetchSegment.mockResolvedValueOnce(initial).mockResolvedValueOnce(fresh2)
    mocks.updateSegment
      .mockRejectedValueOnce(
        changeConflict([{ field: 'surface', concerns: 'way', old: 'Schotter', new: 'Asphalt' }], { state: 'state-1' }),
      )
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
      .mockRejectedValueOnce(
        changeConflict([{ field: 'surface', concerns: 'way', old: 'Naturweg', new: 'Asphalt' }], { state: 'state-3' }),
      )

    render(
      <QueryClientProvider client={queryClient}>
        <SegmentEditModal segment={initial} onClose={vi.fn()} />
      </QueryClientProvider>,
    )

    fireEvent.change(await screen.findByDisplayValue('Alt'), { target: { value: 'Lokal geändert' } })
    await chooseAsphalt()
    save()
    const q = await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' })
    fireEvent.click(within(q).getByRole('radio', { name: /Nein, die Angabe war falsch/ }))
    fireEvent.click(within(q).getByRole('button', { name: 'Speichern' }))

    expect(await screen.findByText('Das Segment wurde inzwischen geändert')).toBeInTheDocument()
    expect(screen.queryByRole('dialog', { name: 'Hat sich der Weg verändert?' })).not.toBeInTheDocument()
    expect(screen.getByDisplayValue('Lokal geändert')).toBeInTheDocument()
    expect(mocks.addToast).not.toHaveBeenCalled()
    await screen.findByDisplayValue('Neu geladen')
    save()
    const next = await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' })
    expect(next).toHaveTextContent('BelagNaturweg → wird zuAsphalt')
    expect(within(next).queryByRole('radio', { checked: true })).toBeNull()
    expect(mocks.updateSegment).toHaveBeenLastCalledWith('seg-1', {
      state: 'state-3',
      name: 'Lokal geändert',
      segment_type_meta: { surface: 'Asphalt' },
    })
  })

  async function chooseAsphalt() {
    const select = (await screen.findByRole('option', { name: 'Asphalt' })).closest('select')!
    await waitFor(() => expect(select).toBeEnabled())
    fireEvent.change(select, { target: { value: 'Asphalt' } })
    return select
  }

  it('uses the opening snapshot and merges the local surface with newly loaded difficulty', async () => {
    const initial = segmentFixture({ segment_type: 'trail' })
    const fresh = { ...initial, state: 'fresh', segment_type_meta: { mtb_scale: 'S2' } }
    mocks.fetchSegment.mockResolvedValueOnce(initial).mockResolvedValueOnce(fresh)
    mocks.updateSegment
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
      .mockResolvedValueOnce(fresh)
    const close = renderModal(segmentFixture({ state: 'stale-list' }))
    const surface = await chooseAsphalt()
    save()
    await screen.findByText('Das Segment wurde inzwischen geändert')
    expect(mocks.updateSegment).toHaveBeenNthCalledWith(1, 'seg-1', {
      state: 'initial-state',
      segment_type_meta: { surface: 'Asphalt' },
    })
    expect(surface).toHaveValue('Asphalt')
    await waitFor(() => expect(surface).toBeEnabled())
    save()
    await waitFor(() => expect(close).toHaveBeenCalledOnce())
    expect(mocks.updateSegment).toHaveBeenLastCalledWith('seg-1', {
      state: 'fresh',
      segment_type_meta: { surface: 'Asphalt', mtb_scale: 'S2' },
    })
  })

  it.each(['2026-10-15', '2026-10-18'])(
    'retries a lost answer unchanged and reloads the actual start %s without claiming success',
    async day => {
      const initial = segmentFixture({ segment_type_meta: { surface: 'Naturweg' } })
      const fresh = segmentFixture({
        state: 'new-state',
        description: 'Neu geladen',
        segment_type_meta: { surface: 'Asphalt' },
        current_version_valid_from_at: new Date(day + 'T00:00:00').toISOString(),
      })
      mocks.fetchSegment.mockResolvedValueOnce(initial).mockResolvedValueOnce(fresh)
      mocks.updateSegment
        .mockRejectedValueOnce(changeConflict([{ field: 'surface', concerns: 'way', old: 'Naturweg', new: 'Asphalt' }]))
        .mockRejectedValueOnce(new Error('response lost'))
        .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
      const close = renderModal(initial)
      await chooseAsphalt()
      save()
      const question = within(await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' }))
      fireEvent.change(question.getByLabelText('Gültig ab'), { target: { value: '2026-10-15' } })
      fireEvent.change(question.getByLabelText('Notiz (freiwillig)'), { target: { value: 'Meine Notiz' } })
      fireEvent.click(question.getByRole('button', { name: 'Speichern' }))
      await question.findByRole('alert')
      fireEvent.click(question.getByRole('button', { name: 'Speichern' }))
      await screen.findByDisplayValue('Neu geladen')
      expect(mocks.updateSegment.mock.calls[2]).toEqual(mocks.updateSegment.mock.calls[1])
      expect(mocks.updateSegment.mock.calls[2][1].version_change).toMatchObject({
        valid_from_day: '2026-10-15',
        note: 'Meine Notiz',
      })
      expect(screen.getByText('Das Segment wurde inzwischen geändert')).toBeInTheDocument()
      expect(mocks.addToast).not.toHaveBeenCalled()
      expect(close).not.toHaveBeenCalled()
      fireEvent.click(screen.getByRole('checkbox', { name: /Der Weg hat sich verändert/ }))
      save()
      const next = within(await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' }))
      expect(next.getByLabelText('Notiz (freiwillig)')).toHaveValue('')
      expect(next.getByLabelText('Gültig ab')).toHaveAttribute(
        'min',
        day === '2026-10-15' ? '2026-10-16' : '2026-10-19',
      )
    },
  )

  it('clears the manual version after a lost response and reports its actual start', async () => {
    const initial = segmentFixture()
    const fresh = { ...initial, state: 'fresh', current_version_valid_from_at: new Date(2026, 9, 15).toISOString() }
    mocks.fetchSegment.mockResolvedValueOnce(initial).mockResolvedValueOnce(fresh)
    mocks.updateSegment
      .mockRejectedValueOnce(new Error('response lost'))
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
    const close = renderModal(initial)
    await waitFor(() => expect(direction()).toBeEnabled())
    const manual = screen.getByRole('checkbox', { name: /Der Weg hat sich verändert/ })
    fireEvent.click(manual)
    save()
    const q = within(await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' }))
    fireEvent.change(q.getByLabelText('Gültig ab'), { target: { value: '2026-10-15' } })
    fireEvent.click(q.getByRole('button', { name: 'Speichern' }))
    await q.findByRole('alert')
    fireEvent.click(q.getByRole('button', { name: 'Speichern' }))
    expect(await screen.findByText(/Seit dem 15.10.2026, 00:00 gilt eine neue Version/)).toBeInTheDocument()
    expect(screen.getByText(/nicht mehr angekreuzt/)).toBeInTheDocument()
    expect(manual).not.toBeChecked()
    save()
    expect(close).toHaveBeenCalledOnce()
    expect(mocks.updateSegment).toHaveBeenCalledTimes(2)
    expect(mocks.addToast).not.toHaveBeenCalled()
  })

  it('keeps a pending version for the same start and names the dropped surface after a type change', async () => {
    const initial = segmentFixture({ segment_type: 'trail', segment_type_meta: { mtb_scale: 'S2' } })
    const fresh = { ...initial, state: 'fresh', segment_type: 'wintersport', segment_type_meta: {} }
    mocks.fetchSegment.mockResolvedValueOnce(initial).mockResolvedValueOnce(fresh)
    mocks.updateSegment.mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
    renderModal(initial)
    await chooseAsphalt()
    await toggleDirection()
    const manual = screen.getByRole('checkbox', { name: /Der Weg hat sich verändert/ })
    fireEvent.click(manual)
    save()
    const q = within(await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' }))
    expect(q.getByText(/Wenn beides Verschiedenes bedeutet/)).toBeInTheDocument()
    fireEvent.click(q.getByRole('button', { name: 'Speichern' }))
    expect(await screen.findByText(/entfallen: Belag\./)).toBeInTheDocument()
    expect(manual).toBeChecked()
    expect(screen.queryByText(/nicht mehr angekreuzt/)).toBeNull()
  })

  it('does not send reverted sport choices or overwrite newer sports on conflict', async () => {
    const initial = segmentFixture({ segment_type: 'trail', allowed_predicates: [{ sport: 'cycling' }] })
    const fresh = { ...initial, state: 'fresh', description: 'Neu geladen', allowed_predicates: [{ sport: 'running' }] }
    mocks.fetchSegment.mockResolvedValueOnce(initial).mockResolvedValueOnce(fresh)
    mocks.updateSegment
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
      .mockResolvedValueOnce(fresh)
    const close = renderModal(initial)
    await chooseAsphalt()
    const running = screen.getByRole('checkbox', { name: 'Laufen & Wandern' })
    fireEvent.click(running)
    fireEvent.click(running)
    save()
    await screen.findByDisplayValue('Neu geladen')
    save()
    await waitFor(() => expect(close).toHaveBeenCalledOnce())
    for (const [, payload] of mocks.updateSegment.mock.calls) expect(payload).not.toHaveProperty('allowed_predicates')
  })

  it('rejects mistyped years before the first dated version', async () => {
    renderModal()
    await waitFor(() => expect(direction()).toBeEnabled())
    fireEvent.click(screen.getByRole('checkbox', { name: /Der Weg hat sich verändert/ }))
    save()
    const q = within(await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' }))
    const date = q.getByLabelText('Gültig ab')
    expect(date).toHaveAttribute('min', '1900-01-01')
    for (const value of ['0026-10-15', '1899-12-31']) {
      fireEvent.change(date, { target: { value } })
      expect(q.getByRole('alert')).toHaveTextContent('Prüfe das Jahr')
      expect(q.getByRole('button', { name: 'Speichern' })).toBeDisabled()
    }
    fireEvent.change(date, { target: { value: '1900-01-01' } })
    expect(q.getByRole('button', { name: 'Speichern' })).toBeEnabled()
    expect(mocks.updateSegment).not.toHaveBeenCalled()
  })

  it.each([
    ['2026-10-15T06:59:59Z', '2026-10-14'],
    ['2026-10-15T07:00:01Z', '2026-10-15'],
  ])('uses the submitted zone for today at %s', async (now, day) => {
    const zone = vi.spyOn(taskSchedule, 'browserTimeZone').mockReturnValue('America/Los_Angeles')
    vi.useFakeTimers({ toFake: ['Date'], now: Date.parse(now) })
    try {
      mocks.updateSegment.mockResolvedValueOnce(segmentFixture())
      const close = renderModal()
      await waitFor(() => expect(direction()).toBeEnabled())
      fireEvent.click(screen.getByRole('checkbox', { name: /Der Weg hat sich verändert/ }))
      save()
      const q = within(await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' }))
      expect(q.getByLabelText('Gültig ab')).toHaveValue(day)
      expect(q.getByLabelText('Gültig ab')).toHaveAttribute('max', day)
      fireEvent.click(q.getByRole('button', { name: 'Speichern' }))
      await waitFor(() => expect(close).toHaveBeenCalledOnce())
      expect(mocks.updateSegment.mock.calls[0][1].version_change).toMatchObject({
        time_zone: 'America/Los_Angeles',
        valid_from_day: day,
      })
    } finally {
      vi.useRealTimers()
      zone.mockRestore()
    }
  })

  it('can date the first surface entry explicitly', async () => {
    mocks.updateSegment.mockResolvedValueOnce(segmentFixture())
    const close = renderModal()
    await chooseAsphalt()
    fireEvent.click(screen.getByRole('checkbox', { name: /Der Weg hat sich verändert/ }))
    save()
    const question = within(await screen.findByRole('dialog', { name: 'Hat sich der Weg verändert?' }))
    fireEvent.change(question.getByLabelText('Gültig ab'), { target: { value: '2026-10-15' } })
    fireEvent.click(question.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(close).toHaveBeenCalledOnce())
    expect(mocks.updateSegment).toHaveBeenCalledWith('seg-1', {
      state: 'initial-state',
      segment_type_meta: { surface: 'Asphalt' },
      version_change: {
        kind: 'changed_since',
        valid_from_day: '2026-10-15',
        time_zone: Intl.DateTimeFormat().resolvedOptions().timeZone,
        comparable: false,
      },
    })
  })

  it('discards a privacy zone confirmation when a concurrent edit causes 409 segment_changed', async () => {
    const initial = segmentFixture({ state: 'state-1', visibility: 'private' })
    const fresh = segmentFixture({ state: 'state-2', visibility: 'private', description: 'Remote' })
    mocks.fetchSegment.mockResolvedValueOnce(initial).mockResolvedValueOnce(fresh)
    mocks.updateSegment
      .mockRejectedValueOnce(privacyConflict())
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
      .mockResolvedValueOnce(fresh)

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })
    render(
      <QueryClientProvider client={queryClient}>
        <SegmentEditModal segment={initial} onClose={vi.fn()} />
      </QueryClientProvider>,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Geteilt wählen' }))
    save()
    press(await latestModal('In einer privaten Zone'), 'Trotzdem freigeben')

    expect(await screen.findByText('Das Segment wurde inzwischen geändert')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByDisplayValue('Remote')).toBeInTheDocument())
    expect(mocks.addToast).not.toHaveBeenCalled()

    // Re-saving must NOT reuse privacy_zone_confirmed from before the conflict
    save()
    await waitFor(() => expect(mocks.updateSegment).toHaveBeenCalledTimes(3))
    expect(mocks.updateSegment).toHaveBeenLastCalledWith('seg-1', {
      state: 'state-2',
      visibility: 'shared',
      access_scope_id: 'scope-1',
    })
  })

  it('changes nothing when the type is changed and set back', async () => {
    const onClose = renderModal(
      segmentFixture({
        segment_type: 'trail',
        segment_type_meta: { surface: 'Naturweg', mtb_scale: 'S2', difficulty_color: 'red' },
      }),
    )
    const pick = (name: string) => fireEvent.click(screen.getByRole('radio', { name }))
    await waitFor(() => expect(screen.getByRole('radio', { name: 'Standard' })).toBeEnabled())
    pick('Standard')
    expect(direction()).toBeChecked()
    pick('Wintersport')
    pick('Trail')
    expect(direction()).toBeChecked()
    save()
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(mocks.updateSegment).not.toHaveBeenCalled()
  })

  const pickType = async (...names: string[]) => {
    for (const name of names) {
      await waitFor(() => expect(screen.getByRole('radio', { name })).toBeEnabled())
      fireEvent.click(screen.getByRole('radio', { name }))
    }
  }
  const savedSports = async (): Promise<string[]> => {
    save()
    await waitFor(() => expect(mocks.updateSegment).toHaveBeenCalled())
    return mocks.updateSegment.mock.calls[0][1].allowed_predicates.map((p: { sport: string }) => p.sport)
  }

  it('retains compatible sports when another editor changes the type', async () => {
    const initial = segmentFixture({ segment_type: 'trail', allowed_predicates: [{ sport: 'cycling' }] })
    const fresh = { ...initial, state: 'fresh', segment_type: 'standard', description: 'Neu geladen' }
    mocks.fetchSegment.mockResolvedValueOnce(initial).mockResolvedValueOnce(fresh)
    mocks.updateSegment
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
      .mockResolvedValueOnce(fresh)
    const close = renderModal(initial)
    const running = await screen.findByRole('checkbox', { name: 'Laufen & Wandern' })
    await waitFor(() => expect(running).toBeEnabled())
    fireEvent.click(running)
    save()
    await screen.findByDisplayValue('Neu geladen')
    save()
    await waitFor(() => expect(close).toHaveBeenCalledOnce())
    const request = mocks.updateSegment.mock.calls[1][1]
    expect(request.state).toBe('fresh')
    expect(request.segment_type).toBeUndefined()
    expect(request.allowed_predicates.map((p: { sport: string }) => p.sport)).toEqual(
      expect.arrayContaining(['cycling', 'running']),
    )
  })

  it('brings back the sports of the first type, also after a choice for another one', async () => {
    mocks.updateSegment.mockResolvedValue(segmentFixture())
    renderModal(segmentFixture({ segment_type: 'trail', allowed_predicates: [{ sport: 'cycling' }] }))
    await pickType('Wintersport')
    fireEvent.click(screen.getByRole('checkbox', { name: 'Wintersport' }))
    await pickType('Trail')
    fireEvent.click(screen.getByRole('checkbox', { name: 'Laufen & Wandern' }))
    const sports = await savedSports()
    expect(sports).toEqual(expect.arrayContaining(['cycling', 'running']))
    expect(sports).not.toContain('alpine_skiing')
  })

  it.each([
    { from: 'wintersport', stored: 'alpine_skiing', to: 'Standard', want: 'cycling' },
    { from: 'standard', stored: 'cycling', to: 'Wintersport', want: 'alpine_skiing' },
  ])('allows all sports of $to when it accepts none of the stored ones', async ({ from, stored, to, want }) => {
    mocks.updateSegment.mockResolvedValue(segmentFixture())
    renderModal(segmentFixture({ segment_type: from, allowed_predicates: [{ sport: stored }] }))
    await pickType(to)
    const sports = await savedSports()
    expect(sports).toContain(want)
    expect(sports).not.toContain(stored)
  })

  it('locks the settings without a reason until it knows the user', async () => {
    let known: (me: unknown) => void = () => {}
    mocks.getMe.mockReturnValueOnce(new Promise(resolve => (known = resolve)))
    renderModal()
    await waitFor(() => expect(direction()).toBeDisabled())
    expect(screen.queryByText(/wem das Segment gehört/)).not.toBeInTheDocument()
    act(() => known({ user_id: 'user-1', is_admin: false }))
    await waitFor(() => expect(direction()).toBeEnabled())
  })

  it('locks what decides about efforts for an admin on the segment of someone else', async () => {
    mocks.getMe.mockResolvedValue({ user_id: 'admin-1', is_admin: true })
    mocks.updateSegment.mockRejectedValueOnce(new ApiError(403, '', { code: 'segment_settings_owner_only' }))
    renderModal(segmentFixture({ visibility: 'public' }))
    const reason = 'Typ, Sportarten, Richtung und neue Versionen kann nur ändern, wem das Segment gehört.'

    expect(await screen.findByText(reason)).toBeInTheDocument()
    expect(direction()).toBeDisabled()
    expect(screen.getByRole('checkbox', { name: /Der Weg hat sich verändert/ })).toBeDisabled()
    expect(screen.getByRole('radio', { name: 'Trail' })).toBeDisabled()
    expect(screen.getByRole('button', { name: /Richtung umkehren/ })).toBeDisabled()
    expect(screen.getByRole('checkbox', { name: 'Rad' })).toBeDisabled()

    fireEvent.change(screen.getByDisplayValue('Privates Segment'), { target: { value: 'Neuer Name' } })
    save()
    await waitFor(() => expect(screen.getAllByText(reason)).toHaveLength(2))
  })

  it.each([
    { segment_type: 'standard', climb_type: 'bergauf', effort_count: 0, swap: 'von Bergauf auf Bergab' },
    { segment_type: 'trail', climb_type: 'bergab', effort_count: 4, swap: 'von Bergab auf Bergauf' },
    { segment_type: 'standard', climb_type: 'standard', effort_count: 2, swap: null },
    { segment_type: 'lift', climb_type: 'bergfahrt', effort_count: 0, swap: null },
  ])(
    'announces elevation profile swap ($swap) in reverse dialog for $segment_type/$climb_type',
    async ({ segment_type, climb_type, effort_count, swap }) => {
      const seg = segmentFixture({ segment_type, climb_type, effort_count })
      renderModal(seg)

      const reverseBtn = await screen.findByRole('button', { name: /Richtung umkehren/ })
      await waitFor(() => expect(reverseBtn).toBeEnabled())
      fireEvent.click(reverseBtn)

      const modal = await latestModal('Richtung umkehren?')
      if (swap) {
        expect(modal.message).toContain(swap)
      } else {
        expect(modal.message).not.toContain('Höhenprofil')
      }
    },
  )

  it('retries a failed load and keeps focus inside the editor', async () => {
    mocks.fetchSegment.mockRejectedValueOnce(new Error('offline'))
    renderModal()
    const dialog = screen.getByRole('dialog', { name: 'Segment bearbeiten' })
    expect(within(dialog).getByRole('status')).toBeInTheDocument()
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('Fehler beim Laden dieser Ansicht')
    const retry = within(dialog).getByRole('button', { name: 'Erneut versuchen' })
    retry.focus()
    fireEvent.click(retry)
    await screen.findByDisplayValue('Privates Segment')
    expect(mocks.fetchSegment).toHaveBeenCalledTimes(2)
    expect(screen.getByRole('dialog', { name: 'Segment bearbeiten' }).contains(document.activeElement)).toBe(true)
  })

  it('offers no reversal or new version checkbox for a read-only timeline', async () => {
    renderModal(segmentFixture({ versions_read_only: true }))
    await screen.findByDisplayValue('Privates Segment')
    expect(screen.queryByRole('button', { name: /Richtung umkehren/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('checkbox', { name: /Der Weg hat sich verändert/ })).not.toBeInTheDocument()
  })

  it('reverses the loaded snapshot and requires confirmation again after a conflict', async () => {
    let loaded!: (segment: Segment) => void
    mocks.fetchSegment
      .mockReturnValueOnce(new Promise<Segment>(resolve => (loaded = resolve)))
      .mockResolvedValueOnce(segmentFixture({ state: 'second', name: 'Updated' }))
    mocks.reverseSegment
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
      .mockResolvedValueOnce({ efforts_updated: 0 })
    const close = renderModal(segmentFixture({ state: 'stale' }))
    expect(screen.queryByRole('button', { name: /Richtung umkehren/ })).not.toBeInTheDocument()
    loaded(segmentFixture({ state: 'first', name: 'Loaded' }))
    const confirm = async () => {
      const button = await screen.findByRole('button', { name: /Richtung umkehren/ })
      await waitFor(() => expect(button).toBeEnabled())
      fireEvent.click(button)
      press(await latestModal('Richtung umkehren?'), 'Umkehren')
    }
    fireEvent.change(await screen.findByDisplayValue('Loaded'), { target: { value: 'Unsaved' } })
    await confirm()
    await screen.findByDisplayValue('Updated')
    expect(screen.getByRole('dialog', { name: 'Segment bearbeiten' }).contains(document.activeElement)).toBe(true)
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({
        title: 'Das Segment wurde inzwischen geändert',
        message: 'Der Dialog zeigt jetzt die neuen Werte. Nicht gespeicherte Eingaben wurden verworfen.',
        group: expect.any(String),
      }),
    )
    const conflictGroup = mocks.addToast.mock.calls[0][0].group
    mocks.clearGroup.mockClear()
    expect(mocks.reverseSegment.mock.calls).toEqual([['seg-1', 'first']])
    expect(close).not.toHaveBeenCalled()
    await confirm()
    await waitFor(() => expect(close).toHaveBeenCalledOnce())
    expect(mocks.clearGroup).toHaveBeenCalledWith(conflictGroup)
    expect(mocks.clearGroup.mock.invocationCallOrder[0]).toBeLessThan(mocks.reverseSegment.mock.invocationCallOrder[1])
    expect(mocks.reverseSegment.mock.calls).toEqual([
      ['seg-1', 'first'],
      ['seg-1', 'second'],
    ])
  })

  it('invalidates all segment result query keys after reversing and after saving', async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
    const seg = segmentFixture({ climb_type: 'bergauf' })
    mocks.fetchSegment.mockResolvedValue(seg)
    mocks.reverseSegment.mockResolvedValue({ efforts_updated: 0 })
    mocks.updateSegment.mockResolvedValue(seg)

    const onClose = vi.fn()
    const { unmount } = render(
      <QueryClientProvider client={queryClient}>
        <SegmentEditModal segment={seg} onClose={onClose} />
      </QueryClientProvider>,
    )

    const reverseBtn = await screen.findByRole('button', { name: /Richtung umkehren/ })
    await waitFor(() => expect(reverseBtn).toBeEnabled())
    mocks.fetchSegment.mockResolvedValueOnce(segmentFixture({ state: 'background' }))
    await act(async () => queryClient.invalidateQueries({ queryKey: ['segment', seg.id] }))
    expect(mocks.fetchSegment).toHaveBeenCalledOnce()
    invalidateSpy.mockClear()
    fireEvent.click(reverseBtn)
    press(await latestModal('Richtung umkehren?'), 'Umkehren')

    await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
    expect(mocks.reverseSegment).toHaveBeenCalledWith(seg.id, seg.state)
    for (const key of SEGMENT_RESULT_QUERY_KEYS) {
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: [key] })
    }

    invalidateSpy.mockClear()
    unmount()

    render(
      <QueryClientProvider client={queryClient}>
        <SegmentEditModal segment={seg} onClose={onClose} />
      </QueryClientProvider>,
    )
    fireEvent.change(await screen.findByDisplayValue('Privates Segment'), { target: { value: 'Neuer Name' } })
    save()

    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(2))
    for (const key of SEGMENT_RESULT_QUERY_KEYS) {
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: [key] })
    }
  })
})
