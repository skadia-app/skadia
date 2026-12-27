import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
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
  const changeConflict = (changed: unknown[], versions = 1, comparable_default = false) =>
    new ApiError(409, '', {
      code: 'segment_change_kind_required',
      changed,
      versions,
      state: 'initial-state',
      comparable_default,
      current_version_valid_from_at: null,
    })
  const save = () => fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
  const direction = () => screen.getByRole('checkbox', { name: 'In beide Richtungen matchen' })
  const toggleDirection = async () => {
    await waitFor(() => expect(direction()).toBeEnabled())
    fireEvent.click(direction())
  }

  it.each([
    { answer: /Angabe war falsch/, kind: 'correction' },
    { answer: /Der Weg hat sich verändert/, kind: 'changed_since' },
  ])('asks what a change means and sends the answer $kind', async ({ answer, kind }) => {
    mocks.updateSegment.mockRejectedValueOnce(changeConflict(wayOnly)).mockResolvedValueOnce(segmentFixture())
    const onClose = renderModal()
    fireEvent.change(await screen.findByDisplayValue('Privates Segment'), { target: { value: 'Neuer Name' } })
    save()

    const question = await screen.findByRole('dialog', { name: /War die Angabe falsch/ })
    expect(question).toHaveTextContent('OberflächeAsphalt → wird zuNaturweg')
    expect(question).not.toHaveTextContent('heutige Version')
    expect(within(question).getByRole('button', { name: 'Zurück' })).toHaveFocus()
    fireEvent.click(within(question).getByRole('button', { name: answer }))

    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(mocks.updateSegment.mock.calls[0]).toEqual(['seg-1', { name: 'Neuer Name' }])
    expect(mocks.updateSegment.mock.calls[1][0]).toBe('seg-1')
    expect(mocks.updateSegment.mock.calls[1][1]).toMatchObject({
      state: 'initial-state',
      name: 'Neuer Name',
      version_change: { kind },
    })
  })

  it('does not list the sports when all of them count for the old and the new type', async () => {
    const all = (type: 'standard' | 'wintersport') => segmentPredicatesForSelection(type, null)
    mocks.updateSegment.mockRejectedValueOnce(
      changeConflict([
        { field: 'segment_type', concerns: 'rules', old: 'wintersport', new: 'standard' },
        { field: 'allowed_predicates', concerns: 'rules', old: all('wintersport'), new: all('standard') },
      ]),
    )
    renderModal(segmentFixture({ segment_type: 'wintersport' }))
    await toggleDirection()
    save()
    const question = await screen.findByRole('dialog', { name: 'Ab wann gilt das?' })
    expect(question).toHaveTextContent('Wintersport → wird zuStandard')
    expect(question).not.toHaveTextContent('Erlaubte Sportarten')
  })

  it('keeps the input and shows no error after going back', async () => {
    mocks.updateSegment.mockRejectedValueOnce(changeConflict(rulesOnly, 2))
    const onClose = renderModal()
    await toggleDirection()
    save()

    const question = await screen.findByRole('dialog', { name: 'Ab wann gilt das?' })
    expect(question).toHaveTextContent('Ja → wird zuNein')
    expect(question).toHaveTextContent('nur für die heutige Version')
    fireEvent.click(within(question).getByRole('button', { name: 'Zurück' }))

    expect(screen.queryByRole('dialog', { name: 'Ab wann gilt das?' })).not.toBeInTheDocument()
    expect(direction()).not.toBeChecked()
    expect(screen.queryByText(/Fehler beim Speichern/)).not.toBeInTheDocument()
    expect(onClose).not.toHaveBeenCalled()
    expect(mocks.updateSegment).toHaveBeenCalledOnce()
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

    const question = await screen.findByRole('dialog', { name: /Waren die Angaben falsch/ })
    expect(question).toHaveTextContent('Segment-TypStandard → wird zuTrail')
    expect(question).toHaveTextContent('Erlaubte Sportartenohne Einschränkung → ')
    expect(question).toHaveTextContent('MTB-Skalakeine Angabe → wird zuS2')
    expect(question).toHaveTextContent('speichere zuerst nur die Berichtigung')
  })

  it('asks about the change and then about the zone, and the last request carries both answers', async () => {
    mocks.updateSegment
      .mockRejectedValueOnce(changeConflict(rulesOnly))
      .mockRejectedValueOnce(privacyConflict())
      .mockResolvedValueOnce({ ...segmentFixture(), recalculation_run_id: 'run-1' })
    renderModal()
    await toggleDirection()
    fireEvent.click(screen.getByRole('button', { name: 'Geteilt wählen' }))
    save()
    fireEvent.click(await screen.findByRole('button', { name: /War falsch eingestellt/ }))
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

  it('creates a new version on request without a question', async () => {
    mocks.updateSegment.mockResolvedValue(segmentFixture())
    renderModal()
    await waitFor(() => expect(direction()).toBeEnabled())
    fireEvent.click(screen.getByRole('checkbox', { name: /Der Weg hat sich verändert/ }))
    save()
    await waitFor(() =>
      expect(mocks.updateSegment).toHaveBeenCalledWith(
        'seg-1',
        expect.objectContaining({
          state: 'initial-state',
          version_change: expect.objectContaining({ kind: 'changed_since', comparable: false }),
        }),
      ),
    )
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

  it('offers no reversal for a read-only timeline', async () => {
    renderModal(segmentFixture({ versions_read_only: true }))
    await screen.findByDisplayValue('Privates Segment')
    expect(screen.queryByRole('button', { name: /Richtung umkehren/ })).not.toBeInTheDocument()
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
