import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import LLMWriteTrustLimit from '@/components/LLMWriteTrustLimit'
import { fetchWriteTrustLimit, saveWriteTrustLimit } from '@/api/llmSettings'

vi.mock('@/api/llmSettings', () => ({
  fetchWriteTrustLimit: vi.fn(),
  saveWriteTrustLimit: vi.fn(),
}))

function renderLimit() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <LLMWriteTrustLimit />
    </QueryClientProvider>,
  )
}

describe('LLMWriteTrustLimit', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(fetchWriteTrustLimit).mockResolvedValue({
      max_auto_confirm_level: 'auto_single',
      default_level: 'auto_single',
    })
  })

  it('shows the current limit and marks the default', async () => {
    renderLimit()

    const radio = await screen.findByRole('radio', { name: /Einzelne Änderungen automatisch/ })
    expect(radio).toBeChecked()
    expect(screen.getByText('(Standard)')).toBeInTheDocument()
    expect(
      screen.getByText(/Ohne eigene Einstellung gilt der Standard: Einzelne Änderungen automatisch/),
    ).toBeInTheDocument()
  })

  it('saves a new limit', async () => {
    vi.mocked(saveWriteTrustLimit).mockResolvedValue({
      max_auto_confirm_level: 'auto_all',
      default_level: 'auto_single',
    })
    renderLimit()

    fireEvent.click(await screen.findByRole('radio', { name: /Alle Änderungen automatisch/ }))

    await waitFor(() => expect(saveWriteTrustLimit).toHaveBeenCalledWith('auto_all'))
    expect(await screen.findByRole('status')).toHaveTextContent('Gespeichert.')
    expect(screen.getByRole('radio', { name: /Alle Änderungen automatisch/ })).toBeChecked()
  })

  it('does not save when the current limit is selected again', async () => {
    renderLimit()

    fireEvent.click(await screen.findByRole('radio', { name: /Einzelne Änderungen automatisch/ }))

    expect(saveWriteTrustLimit).not.toHaveBeenCalled()
  })

  it('shows an error and keeps the old limit when saving fails', async () => {
    vi.mocked(saveWriteTrustLimit).mockRejectedValue(new Error('forbidden'))
    renderLimit()

    fireEvent.click(await screen.findByRole('radio', { name: /Keine automatischen Änderungen/ }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Die Obergrenze konnte nicht gespeichert werden.')
    expect(screen.getByRole('radio', { name: /Einzelne Änderungen automatisch/ })).toBeChecked()
  })
})
