import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import RecomputeModal from './RecomputeModal'

const mocks = vi.hoisted(() => ({ startRecomputeAll: vi.fn() }))

vi.mock('@/api/activities', () => ({ startRecomputeAll: mocks.startRecomputeAll }))

function renderModal() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
  const onClose = vi.fn()
  const onSuccess = vi.fn()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
  )
  render(<RecomputeModal activityIds={['a1', 'a2']} onClose={onClose} onSuccess={onSuccess} />, { wrapper })
  return { onClose, onSuccess, invalidate }
}

describe('RecomputeModal', () => {
  beforeEach(() => {
    mocks.startRecomputeAll.mockReset()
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
})
