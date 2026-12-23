import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import SegmentEditModal from './SegmentEditModal'
import type { Segment } from '@/api/segments'

const mocks = vi.hoisted(() => ({
  fetchSegment: vi.fn(),
  updateSegment: vi.fn(),
  publishSegment: vi.fn(),
  reverseSegment: vi.fn(),
  getMe: vi.fn(),
  openModal: vi.fn(),
  addToast: vi.fn(),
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
  useToast: () => ({ addToast: mocks.addToast }),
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
    mocks.fetchSegment.mockImplementation((id: string) => Promise.resolve(segmentFixture({ id })))
    mocks.getMe.mockResolvedValue({ user_id: 'user-1', is_admin: false })
  })

  it('starts at the visibility on request', async () => {
    renderModal(segmentFixture(), true)
    expect(screen.getByRole('combobox', { name: 'Sichtbarkeit' })).toHaveFocus()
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
    expect(offered()).toEqual(['Rundkurs'])
    close()
    renderModal()
    expect(offered()).toContain('Standard')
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
    const access = { visibility: 'shared', access_scope_id: 'scope-1' }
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
})
