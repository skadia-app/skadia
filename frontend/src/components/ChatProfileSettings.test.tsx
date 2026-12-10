import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import '@testing-library/jest-dom'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ChatProfileSettings from './ChatProfileSettings'
import { apiFetch } from '@/lib/auth'

const PRESETS = {
  tiny: {
    max_tools: 4,
    tool_exposure: 'auto',
    max_hops: 6,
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
    tool_exposure: 'auto',
    max_hops: 6,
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
    tool_exposure: 'auto',
    max_hops: 6,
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
    tool_exposure: 'full',
    max_hops: 12,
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

const mockState = vi.hoisted(() => ({
  saved: undefined as Record<string, unknown> | undefined,
  defaults: {} as Record<string, unknown>,
}))

const BASE_DEFAULTS = {
  default_profile: 'auto',
  auto_resolved_profile: 'medium',
  auto_budget_profile: 'small',
  budget_profile: 'small',
  budget_resolved_from: 'context_window',
  capability_profile: 'medium',
  capability_resolved_from: 'model_name',
  active_context_window: 32768,
  presets: PRESETS,
}

vi.mock('@/lib/auth', () => ({
  apiFetch: vi.fn(async (path: string) => ({
    ok: true,
    status: 200,
    json: async () => {
      if (path === '/api/v1/settings/ml/chat-profile-defaults') return mockState.defaults
      if (path === '/api/v1/settings/ml/user') return mockState.saved ? { chat_profile: mockState.saved } : {}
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
    mockState.saved = undefined
    mockState.defaults = BASE_DEFAULTS
  })

  it('does not seed or offer a hard-coded skadia-default model', async () => {
    renderSettings()

    expect(await screen.findByText('AI-Agent')).toBeInTheDocument()
    expect(screen.queryByText(/skadia-default/)).not.toBeInTheDocument()
    expect(screen.queryByLabelText('LLM-Modell')).not.toBeInTheDocument()
  })

  it('loads auto preset defaults and active context window from the backend contract', async () => {
    renderSettings()

    expect(await screen.findAllByRole('option', { name: 'Automatisch (Robust)' })).toHaveLength(2)
    expect(apiFetch).toHaveBeenCalledWith('/api/v1/settings/ml/chat-profile-defaults')

    fireEvent.click(screen.getByRole('button', { name: 'Tools & Routing' }))
    const maxTools = screen.getByText('Max. Tools pro Anfrage').closest('div')
    expect(maxTools).not.toBeNull()
    expect(within(maxTools as HTMLElement).getByText('6')).toBeInTheDocument()
    const multiTool = screen.getByText('Tool-Aufrufe pro Antwort').closest('div')
    expect(multiTool).not.toBeNull()
    expect(within(multiTool as HTMLElement).getByText('4')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Prompt & Kontext' }))
    const history = screen.getByText('Chat-History (Nachrichten)').closest('div')
    expect(history).not.toBeNull()
    expect(within(history as HTMLElement).getByText('10')).toBeInTheDocument()
    expect(screen.getByLabelText('Max. Kontext-Tokens')).toHaveValue(32768)
  })

  it('switching to custom omits max_context_tokens and clearing optional input does not produce zero', async () => {
    renderSettings()

    const select = await screen.findByLabelText('Agent-Profil')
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

  async function openTools() {
    fireEvent.click(await screen.findByRole('button', { name: 'Tools & Routing' }))
  }

  async function savePayload() {
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    let payload: Record<string, any> = {}
    await waitFor(() => {
      const putCall = vi
        .mocked(apiFetch)
        .mock.calls.find(([path, init]) => path === '/api/v1/settings/ml/user/chat_profile' && init?.method === 'PUT')
      expect(putCall).toBeDefined()
      payload = JSON.parse(String(putCall?.[1]?.body))
    })
    return payload
  }

  it('shows budget and model class with their origin', async () => {
    renderSettings()

    expect(await screen.findByText('Budget: small (aus Kontextfenster 32768)')).toBeInTheDocument()
    expect(screen.getByText('Modellklasse: medium (aus Modellname)')).toBeInTheDocument()
  })

  it('marks a user-chosen model class and previews class-driven fields', async () => {
    mockState.saved = { enabled: true, base_profile: 'auto', capability_profile: 'large', overrides: {} }
    renderSettings()

    expect(await screen.findByText('Modellklasse: large (selbst gewählt)')).toBeInTheDocument()
    expect(screen.getByText('Budget: small (aus Kontextfenster 32768)')).toBeInTheDocument()
    expect(screen.getByLabelText('Modellklasse')).toHaveValue('large')

    await openTools()
    // Budget field follows small, class field follows large.
    expect(
      within(screen.getByText('Max. Tools pro Anfrage').closest('div') as HTMLElement).getByText('6'),
    ).toBeInTheDocument()
    expect(
      within(screen.getByText('Tool-Aufrufe pro Antwort').closest('div') as HTMLElement).getByText('5'),
    ).toBeInTheDocument()
  })

  it('lets the user pick the model class in auto mode and saves it', async () => {
    renderSettings()

    const capability = await screen.findByLabelText('Modellklasse')
    expect(capability).toBeEnabled()
    expect(within(capability).getByRole('option', { name: 'Automatisch (Robust)' })).toBeInTheDocument()
    fireEvent.change(capability, { target: { value: 'tiny' } })

    expect(screen.getByText('Modellklasse: tiny (selbst gewählt)')).toBeInTheDocument()
    const payload = await savePayload()
    expect(payload.base_profile).toBe('auto')
    expect(payload.capability_profile).toBe('tiny')
  })

  it('disables the model class selection for an explicit preset and clears it', async () => {
    mockState.saved = { enabled: true, base_profile: 'auto', capability_profile: 'large', overrides: {} }
    renderSettings()

    fireEvent.change(await screen.findByLabelText('Agent-Profil'), { target: { value: 'small' } })

    expect(screen.getByLabelText('Modellklasse')).toBeDisabled()
    expect(screen.getByText('Budget: small (selbst gewählt)')).toBeInTheDocument()
    expect(screen.getByText('Modellklasse: small (selbst gewählt)')).toBeInTheDocument()
    const payload = await savePayload()
    expect(payload.capability_profile).toBe('')
  })

  it('sends tool_exposure and max_hops instead of use_router and skips replay_turns', async () => {
    mockState.defaults = {
      ...BASE_DEFAULTS,
      presets: { ...PRESETS, small: { ...PRESETS.small, replay_turns: 1 } },
    }
    renderSettings()

    fireEvent.change(await screen.findByLabelText('Agent-Profil'), { target: { value: 'custom' } })
    await openTools()
    fireEvent.change(screen.getByLabelText('Tool-Bereitstellung'), { target: { value: 'index' } })
    fireEvent.change(screen.getByLabelText('Max. Arbeitsschritte'), { target: { value: '9' } })

    const payload = await savePayload()
    expect(payload.overrides.tool_exposure).toBe('index')
    expect(payload.overrides.max_hops).toBe(9)
    expect(payload.overrides).not.toHaveProperty('use_router')
    expect(payload.overrides).not.toHaveProperty('replay_turns')
    expect(payload.overrides).not.toHaveProperty('max_context_tokens')
  })

  it.each([
    [false, 'full', 'Alle Tools'],
    [true, 'auto', 'Automatisch'],
  ])('maps a stored use_router=%s to tool_exposure=%s', async (useRouter, exposure, label) => {
    mockState.saved = { enabled: true, base_profile: 'custom', overrides: { use_router: useRouter, max_tools: 7 } }
    renderSettings()

    await openTools()
    const select = screen.getByLabelText('Tool-Bereitstellung') as HTMLSelectElement
    expect(select.value).toBe(exposure)
    expect(within(select).getByRole('option', { name: label })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('switch', { name: 'Aktiviert' }))
    const payload = await savePayload()
    expect(payload.overrides.tool_exposure).toBe(exposure)
    expect(payload.overrides).not.toHaveProperty('use_router')
    expect(payload.overrides.max_tools).toBe(7)
  })

  it('keeps a stored tool_exposure when a legacy use_router is also present', async () => {
    mockState.saved = {
      enabled: true,
      base_profile: 'custom',
      overrides: { use_router: false, tool_exposure: 'domains' },
    }
    renderSettings()

    await openTools()
    expect(screen.getByLabelText('Tool-Bereitstellung')).toHaveValue('domains')
  })

  it('bounds max_hops to 2-16 and explains max_tools', async () => {
    renderSettings()

    await openTools()
    const hops = screen.getByLabelText('Max. Arbeitsschritte')
    expect(hops).toHaveAttribute('min', '2')
    expect(hops).toHaveAttribute('max', '16')
    expect(screen.getByText(/Maximale Arbeitsschritte pro Antwort/)).toBeInTheDocument()
    expect(screen.getByText(/Begrenzt nur, wie viele Tools gleichzeitig vollständig geladen sind/)).toBeInTheDocument()
    expect(screen.getByText(/Das Modell sieht alle Tools mit voller Beschreibung/)).toBeInTheDocument()
  })

  it('hints when a custom context cap is far below the model window', async () => {
    mockState.saved = { enabled: true, base_profile: 'custom', overrides: { max_context_tokens: 8192 } }
    renderSettings()

    fireEvent.click(await screen.findByRole('button', { name: 'Prompt & Kontext' }))
    expect(screen.getByRole('note')).toHaveTextContent('8192')
    expect(screen.getByRole('note')).toHaveTextContent('32768')

    fireEvent.change(screen.getByLabelText('Max. Kontext-Tokens'), { target: { value: '20000' } })
    expect(screen.queryByRole('note')).not.toBeInTheDocument()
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
