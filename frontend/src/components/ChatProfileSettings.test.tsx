import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import '@testing-library/jest-dom'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ChatProfileSettings from './ChatProfileSettings'
import { apiFetch } from '@/lib/auth'

const PRESETS = {
  tiny: {
    max_tools: 4,
    use_router: true,
    max_tools_per_turn: 1,
    tool_result_limit: 5,
    enable_sql_agent: false,
    few_shot_count: 3,
    system_prompt_mode: 'compact',
    max_context_tokens: 4096,
    history_messages: 5,
    temperature: 0.2,
    top_p: 0.8,
    presence_penalty: 0.3,
    max_response_tokens: 1000,
  },
  small: {
    max_tools: 6,
    use_router: true,
    max_tools_per_turn: 3,
    tool_result_limit: 12,
    enable_sql_agent: true,
    few_shot_count: 3,
    system_prompt_mode: 'compact',
    max_context_tokens: 12000,
    history_messages: 10,
    temperature: 0.3,
    top_p: 0.9,
    presence_penalty: 0.3,
    max_response_tokens: 3000,
  },
  medium: {
    max_tools: 10,
    use_router: true,
    max_tools_per_turn: 4,
    tool_result_limit: 15,
    enable_sql_agent: true,
    few_shot_count: 2,
    system_prompt_mode: 'standard',
    max_context_tokens: 32000,
    history_messages: 20,
    temperature: 0.5,
    top_p: 0.9,
    presence_penalty: 0.4,
    max_response_tokens: 6000,
  },
  large: {
    max_tools: 20,
    use_router: false,
    max_tools_per_turn: 5,
    tool_result_limit: 50,
    enable_sql_agent: true,
    few_shot_count: 0,
    system_prompt_mode: 'rich',
    max_context_tokens: 128000,
    history_messages: 30,
    temperature: 0.7,
    top_p: 0.95,
    presence_penalty: 0.5,
    max_response_tokens: 12000,
  },
}

vi.mock('@/lib/auth', () => ({
  apiFetch: vi.fn(async (path: string) => ({
    ok: true,
    status: 200,
    json: async () => {
      if (path === '/api/v1/settings/ml/chat-profile-defaults') {
        return {
          default_profile: 'auto',
          auto_resolved_profile: 'medium',
          active_context_window: 32768,
          presets: PRESETS,
        }
      }
      return {}
    },
  })),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: vi.fn() }),
}))

function renderSettings() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <ChatProfileSettings />
    </QueryClientProvider>,
  )
}

describe('ChatProfileSettings', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('does not seed or offer a hard-coded skadia-default model', async () => {
    renderSettings()

    expect(await screen.findByText('AI-Agent')).toBeInTheDocument()
    expect(screen.queryByText(/skadia-default/)).not.toBeInTheDocument()
    expect(screen.queryByLabelText('LLM-Modell')).not.toBeInTheDocument()
  })

  it('loads auto preset defaults and active context window from the backend contract', async () => {
    renderSettings()

    expect(await screen.findByRole('option', { name: 'Automatisch (Robust)' })).toBeInTheDocument()
    expect(apiFetch).toHaveBeenCalledWith('/api/v1/settings/ml/chat-profile-defaults')

    fireEvent.click(screen.getByRole('button', { name: 'Tools & Routing' }))
    const maxTools = screen.getByText('Max. Tools pro Anfrage').closest('div')
    expect(maxTools).not.toBeNull()
    expect(within(maxTools as HTMLElement).getByText('10')).toBeInTheDocument()
    const multiTool = screen.getByText('Tool-Aufrufe pro Antwort').closest('div')
    expect(multiTool).not.toBeNull()
    expect(within(multiTool as HTMLElement).getByText('4')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Prompt & Kontext' }))
    const history = screen.getByText('Chat-History (Nachrichten)').closest('div')
    expect(history).not.toBeNull()
    expect(within(history as HTMLElement).getByText('20')).toBeInTheDocument()
    expect(screen.getByLabelText('Max. Kontext-Tokens')).toHaveValue(32768)
  })

  it('switching to custom omits max_context_tokens and clearing optional input does not produce zero', async () => {
    renderSettings()

    const select = await screen.findByRole('combobox')
    fireEvent.change(select, { target: { value: 'custom' } })

    fireEvent.click(screen.getByRole('button', { name: 'Prompt & Kontext' }))
    const ctxInput = screen.getByLabelText('Max. Kontext-Tokens') as HTMLInputElement
    expect(ctxInput.value).toBe('')

    fireEvent.change(ctxInput, { target: { value: '16000' } })
    expect(ctxInput.value).toBe('16000')
    fireEvent.change(ctxInput, { target: { value: '' } })
    expect(ctxInput.value).toBe('')

    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => {
      const putCall = vi
        .mocked(apiFetch)
        .mock.calls.find(([path, init]) => path === '/api/v1/settings/ml/user/chat_profile' && init?.method === 'PUT')
      expect(putCall).toBeDefined()
      const payload = JSON.parse(String(putCall?.[1]?.body))
      expect(payload.base_profile).toBe('custom')
      expect(payload.overrides.max_context_tokens).toBeUndefined()
    })
  })

  it('blocks editing instead of saving fallback defaults when user settings fail to load', async () => {
    vi.mocked(apiFetch).mockImplementation(async (path: string) => {
      if (path === '/api/v1/settings/ml/user') throw new Error('load failed')
      return {
        ok: true,
        status: 200,
        json: async () => ({
          default_profile: 'auto',
          presets: PRESETS,
        }),
      } as Response
    })

    renderSettings()

    expect(await screen.findByText('Agent-Einstellungen konnten nicht geladen werden.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Speichern' })).not.toBeInTheDocument()
  })
})
