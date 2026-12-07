import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import '@testing-library/jest-dom'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import UserLLMModelSettings from './UserLLMModelSettings'
import { fetchUserLLMOptions, saveUserLLMConfig } from '@/api/llmSettings'

vi.mock('@/api/llmSettings', () => ({
  fetchUserLLMOptions: vi.fn(),
  saveUserLLMConfig: vi.fn(),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: vi.fn() }),
}))

function renderComponent() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <UserLLMModelSettings />
    </QueryClientProvider>,
  )
}

describe('UserLLMModelSettings', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('renders nothing when no approved alternatives or stored override exist', async () => {
    vi.mocked(fetchUserLLMOptions).mockResolvedValue([
      {
        role: 'tool_agent',
        default_model: 'primary-model',
        selected_model: null,
        selected_model_valid: true,
        approved_models: [],
      },
    ])

    const { container } = renderComponent()
    await waitFor(() => expect(fetchUserLLMOptions).toHaveBeenCalled())
    expect(container.firstChild).toBeNull()
  })

  it('lets a user select and save an approved alternative model', async () => {
    vi.mocked(fetchUserLLMOptions).mockResolvedValue([
      {
        role: 'tool_agent',
        default_model: 'primary-model',
        selected_model: null,
        selected_model_valid: true,
        approved_models: ['alt-fast', 'alt-smart'],
      },
    ])
    vi.mocked(saveUserLLMConfig).mockResolvedValue({ status: 'saved' })

    renderComponent()

    const select = await screen.findByLabelText('Chat-Modell')
    expect(screen.getByRole('option', { name: 'System-Standard (primary-model)' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'alt-fast' })).toBeInTheDocument()

    fireEvent.change(select, { target: { value: 'alt-smart' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    await waitFor(() => expect(saveUserLLMConfig).toHaveBeenCalledWith('tool_agent', 'alt-smart'))
  })

  it('shows warning and one-click reset when stored override is no longer approved', async () => {
    vi.mocked(fetchUserLLMOptions).mockResolvedValue([
      {
        role: 'tool_agent',
        default_model: 'primary-model',
        selected_model: 'revoked-model',
        selected_model_valid: false,
        approved_models: [],
      },
    ])
    vi.mocked(saveUserLLMConfig).mockResolvedValue({ status: 'saved' })

    renderComponent()

    expect(await screen.findByRole('alert')).toHaveTextContent('revoked-model')
    fireEvent.click(screen.getByRole('button', { name: 'Auf System-Standard zurücksetzen' }))

    await waitFor(() => expect(saveUserLLMConfig).toHaveBeenCalledWith('tool_agent', null))
  })
})
