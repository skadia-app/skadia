import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { Capabilities } from '@/api/routes'
import RecomputeModal from './RecomputeModal'

const FULL_CAPABILITIES = {
  features: {
    geo_poi_enrichment: { configured: true, available: true },
    surface_enrichment: { configured: true, available: true },
    osm_lift_snap: { configured: true, available: true },
  },
} as Capabilities
const CORE_CAPABILITIES = {
  features: {
    geo_poi_enrichment: { configured: false, available: false, reason: 'core_profile' },
    surface_enrichment: { configured: false, available: false, reason: 'core_profile' },
    osm_lift_snap: { configured: false, available: false, reason: 'core_profile' },
  },
} as Capabilities

const mocks = vi.hoisted(() => ({
  startRecomputeAll: vi.fn(),
  reprocessActivity: vi.fn(),
  addToast: vi.fn(),
  capabilities: undefined as Capabilities | undefined,
}))

vi.mock('@/api/activities', () => ({
  startRecomputeAll: mocks.startRecomputeAll,
  reprocessActivity: mocks.reprocessActivity,
}))

vi.mock('@/lib/toast', () => ({ useOptionalToast: () => ({ addToast: mocks.addToast }) }))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: mocks.capabilities }),
}))

function renderModal(activityIds = ['a1', 'a2']) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
  const onClose = vi.fn()
  const onSuccess = vi.fn()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
  )
  render(<RecomputeModal activityIds={activityIds} onClose={onClose} onSuccess={onSuccess} />, { wrapper })
  return { onClose, onSuccess, invalidate }
}

describe('RecomputeModal', () => {
  beforeEach(() => {
    mocks.startRecomputeAll.mockReset()
    mocks.reprocessActivity.mockReset()
    mocks.addToast.mockReset()
    mocks.capabilities = FULL_CAPABILITIES
  })

  it('starts the selected activities as the user’s own background recompute', async () => {
    mocks.startRecomputeAll.mockResolvedValue({ status: 'requested', schedule_id: 'sched-1' })
    const { onSuccess, invalidate } = renderModal()

    await userEvent.click(screen.getByRole('button', { name: 'Berechnen' }))

    await waitFor(() => expect(mocks.startRecomputeAll).toHaveBeenCalledWith({ ids: ['a1', 'a2'], scope: undefined }))
    expect(await screen.findByText('Gestartet ✓')).toBeInTheDocument()
    expect(onSuccess).toHaveBeenCalled()
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['activity', 'a1'] })
  })

  it('says so when another recompute already waits or runs', async () => {
    mocks.startRecomputeAll.mockResolvedValue({ status: 'already_running', schedule_id: 'sched-0' })
    const { onSuccess, onClose } = renderModal()

    await userEvent.click(screen.getByRole('button', { name: 'Berechnen' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Es wartet oder läuft schon eine Neuverarbeitung. Starte die nächste, wenn sie fertig ist.',
    )
    expect(screen.queryByText('Gestartet ✓')).not.toBeInTheDocument()
    expect(onSuccess).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
  })

  it('shows an error when the start fails', async () => {
    mocks.startRecomputeAll.mockRejectedValue(new Error('network'))
    renderModal()
    await userEvent.click(screen.getByRole('button', { name: 'Berechnen' }))
    expect(await screen.findByText('Fehler beim Neuberechnen. Bitte erneut versuchen.')).toBeInTheDocument()
  })

  it('recomputes one activity on its own, so a running bulk recompute does not block it', async () => {
    mocks.reprocessActivity.mockResolvedValue({ job_id: 'job-1' })
    const { onSuccess, invalidate } = renderModal(['a1'])

    await userEvent.click(screen.getByRole('button', { name: 'Berechnen' }))

    await waitFor(() => expect(mocks.reprocessActivity).toHaveBeenCalledWith('a1', undefined))
    expect(mocks.startRecomputeAll).not.toHaveBeenCalled()
    expect(await screen.findByText('Gestartet ✓')).toBeInTheDocument()
    expect(onSuccess).toHaveBeenCalled()
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['activity', 'a1'] })
  })

  it('leaves it to the server what everything is, also on a core server', async () => {
    mocks.capabilities = CORE_CAPABILITIES
    mocks.startRecomputeAll.mockResolvedValue({ status: 'requested', schedule_id: 'sched-1' })
    renderModal()

    await userEvent.click(screen.getByRole('button', { name: 'Berechnen' }))

    await waitFor(() => expect(mocks.startRecomputeAll).toHaveBeenCalledWith({ ids: ['a1', 'a2'], scope: undefined }))
  })

  it('names the parts that recomputing one activity leaves out', async () => {
    mocks.reprocessActivity.mockResolvedValue({ job_id: 'job-1', skipped_scopes: ['summits', 'surfaces'] })
    renderModal(['a1'])

    await userEvent.click(screen.getByRole('button', { name: 'Berechnen' }))

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'info',
        title: 'Alles neu berechnen',
        message: 'Nicht neu berechnet, weil auf diesem Server nicht verfügbar: Gipfel & Pässe und Untergrundtypen.',
        duration: 15000,
      }),
    )
  })

  it('offers only the available scopes to choose from', async () => {
    mocks.capabilities = CORE_CAPABILITIES
    renderModal()

    await userEvent.click(screen.getByRole('radio', { name: 'Details auswählen' }))

    expect(screen.queryByText('Gipfel & Pässe')).not.toBeInTheDocument()
    expect(screen.queryByText('Untergrundtypen')).not.toBeInTheDocument()
    expect(screen.getByText('Anstiege')).toBeInTheDocument()
  })

  it('names a feature the server lacks instead of a generic failure', async () => {
    mocks.startRecomputeAll.mockRejectedValue(
      new ApiError(503, '', { code: 'feature_unavailable', detail: 'english text' }),
    )
    renderModal()

    await userEvent.click(screen.getByRole('button', { name: 'Berechnen' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Diese Funktion ist auf diesem Server gerade nicht verfügbar. Wähle einen anderen Umfang.',
    )
    // The reason stays readable and the start can be tried again.
    expect(screen.getByRole('button', { name: 'Berechnen' })).toBeEnabled()
  })

  it('explains an invalid selection and a switched-off job', async () => {
    mocks.startRecomputeAll.mockRejectedValueOnce(new ApiError(400, '', { detail: 'invalid filter' }))
    renderModal()
    await userEvent.click(screen.getByRole('button', { name: 'Berechnen' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Die Auswahl ist ungültig oder zu groß.')

    mocks.startRecomputeAll.mockRejectedValueOnce(new ApiError(409, '', { error: 'task_disabled' }))
    await userEvent.click(screen.getByRole('button', { name: 'Berechnen' }))
    await waitFor(() =>
      expect(screen.getByRole('alert')).toHaveTextContent(
        'Diese Aufgabe ist durch die Serverkonfiguration ausgeschaltet.',
      ),
    )
  })
})
