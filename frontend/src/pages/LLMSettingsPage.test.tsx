import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import '@testing-library/jest-dom'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import LLMSettingsPage from './LLMSettingsPage'
import {
  type LLMEvalResult,
  type LLMSaveResult,
  fetchLLMConfig,
  deleteLLMModelEval,
  fetchLLMModels,
  runLLMEval,
  saveLLMRole,
  testLLMConnection,
  waiveLLMEval,
} from '@/api/llmSettings'
import { i18n } from '@/i18n/i18n'
import { ToastProvider } from '@/lib/toast'

const mockState = vi.hoisted(() => ({
  configs: [
    {
      role: 'tool_agent',
      backend_type: 'llama_server',
      enabled: false,
      has_api_key: false,
      updated_at: '2026-05-12T00:00:00Z',
      capability_flags: ['tool_calls'],
      eval_status: 'untested',
      eval_report: {},
    },
    {
      role: 'vision',
      backend_type: 'disabled',
      enabled: false,
      has_api_key: false,
      updated_at: '2026-05-12T00:00:00Z',
      capability_flags: [],
      eval_status: 'waived',
      eval_report: { admin_reason: 'manual' },
    },
  ] as any[],
}))

vi.mock('@/api/llmSettings', () => ({
  fetchLLMConfig: vi.fn(async () =>
    mockState.configs.map(config => ({
      revision: '8',
      eval_case_count: config.role === 'tool_agent' ? 12 : 1,
      ...config,
    })),
  ),
  saveLLMRole: vi.fn(),
  fetchLLMModels: vi.fn(),
  fetchOllamaModels: vi.fn(),
  testLLMConnection: vi.fn(),
  runLLMEval: vi.fn(),
  deleteLLMModelEval: vi.fn(),
  waiveLLMEval: vi.fn(),
  fetchWriteTrustLimit: vi.fn(async () => ({ max_auto_confirm_level: 'auto_single', default_level: 'auto_single' })),
  saveWriteTrustLimit: vi.fn(),
}))

vi.mock('@/api/enrichment', () => ({
  fetchEnrichmentSettings: vi.fn(async () => ({})),
  updateEnrichmentSettings: vi.fn(),
}))

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <LLMSettingsPage />
      </ToastProvider>
    </QueryClientProvider>,
  )
}

async function enableSeparateRoles(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole('switch', { name: 'Ein Backend für alle Rollen verwenden' }))
}

describe('LLMSettingsPage', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        enabled: false,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'untested',
        eval_report: {},
      },
      {
        role: 'vision',
        backend_type: 'disabled',
        enabled: false,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: [],
        eval_status: 'waived',
        eval_report: { admin_reason: 'manual' },
      },
    ]
    vi.clearAllMocks()
  })

  it('renders roles from API contract with readable status labels instead of a hard-coded default role', async () => {
    renderPage()

    expect(await screen.findByText('Gemeinsames Backend')).toBeInTheDocument()
    expect(screen.getByText(/Alle aktiven Rollen/)).toBeInTheDocument()
    expect(screen.getByText('Tool-Agent')).toBeInTheDocument()
    expect(screen.getByText('Vision')).toBeInTheDocument()
    expect(screen.getByText('Status: nicht geprüft')).toBeInTheDocument()
    expect(screen.getByText('Status: freigegeben')).toBeInTheDocument()
    expect(screen.queryByText('Standard-LLM')).not.toBeInTheDocument()
    expect(screen.queryByText(/skadia-default/)).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Freigegebene Alternativmodelle für Nutzer/ })).not.toBeInTheDocument()
  })

  it('does not render stale legacy roles as editable cards', async () => {
    mockState.configs = [
      {
        role: 'default',
        backend_type: 'ollama',
        api_base: 'http://ollama:11434/v1',
        model_name: 'qwen3:8b',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: [],
        eval_status: 'untested',
        eval_report: {},
      },
      {
        role: 'vlm',
        backend_type: 'ollama',
        api_base: 'http://ollama:11434/v1',
        model_name: 'qwen3-vl:8b',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: [],
        eval_status: 'untested',
        eval_report: {},
      },
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        enabled: false,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'untested',
        eval_report: {},
      },
    ]
    renderPage()

    expect(await screen.findByText('Gemeinsames Backend')).toBeInTheDocument()
    expect(screen.getByText('Status: nicht geprüft')).toBeInTheDocument()
    expect(screen.queryByText('default')).not.toBeInTheDocument()
    expect(screen.queryByText('vlm')).not.toBeInTheDocument()
  })

  it('submits an admin connection release only with the required reason', async () => {
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        api_base: 'https://llm.example/v1',
        model_name: 'tool-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'failed',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()
    await enableSeparateRoles(user)

    await screen.findByText('Tool-Agent')
    await user.type(screen.getByLabelText('Grund'), 'Manuelle lokale Prüfung')
    await user.click(screen.getByRole('button', { name: 'Freigeben' }))

    expect(waiveLLMEval).toHaveBeenCalledWith('tool_agent', 'Manuelle lokale Prüfung', '8')
  })

  it('chooses a valid backend before saving an enabled role that was disabled', async () => {
    mockState.configs = [
      {
        role: 'vision',
        backend_type: 'disabled',
        enabled: false,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: [],
        eval_status: 'untested',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()
    await enableSeparateRoles(user)

    await user.click(await screen.findByLabelText('Aktiviere Vision'))
    await user.type(await screen.findByPlaceholderText('model.gguf'), 'vision-model')
    expect(screen.queryByRole('button', { name: /Freigegebene Alternativmodelle für Nutzer/ })).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(saveLLMRole).toHaveBeenCalledWith(
      'vision',
      expect.objectContaining({
        backend_type: 'llama_server',
        api_base: 'http://host.containers.internal:8000/v1',
        model_name: 'vision-model',
        enabled: true,
      }),
    )
  })

  it('surfaces warnings returned by save', async () => {
    vi.mocked(saveLLMRole).mockResolvedValueOnce({
      status: 'saved',
      warning: 'custom save warning',
    })
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        api_base: 'https://llm.example/v1',
        model_name: 'tool-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'passed',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()

    await screen.findByText('Gemeinsames Backend')
    await user.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(await screen.findByRole('status')).toHaveTextContent('custom save warning')
  })

  it('shows save errors returned by the role config API', async () => {
    vi.mocked(saveLLMRole).mockRejectedValueOnce(new Error('Backend nicht erreichbar'))
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        api_base: 'https://llm.example/v1',
        model_name: 'tool-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'passed',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()

    await screen.findByText('Gemeinsames Backend')
    await user.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Backend nicht erreichbar')
  })

  it('does not start eval while role settings are dirty', async () => {
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        api_base: 'https://llm.example/v1',
        model_name: 'tool-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'failed',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()
    await enableSeparateRoles(user)

    const modelInput = await screen.findByDisplayValue('tool-model')
    await user.clear(modelInput)
    await user.type(modelInput, 'other-model')

    expect(screen.getByRole('button', { name: 'Evaluierung starten' })).toBeDisabled()
    expect(runLLMEval).not.toHaveBeenCalled()
  })

  it('does not allow connection release while shared role settings are dirty', async () => {
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        api_base: 'https://llm.example/v1',
        model_name: 'tool-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'failed',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()

    const modelInput = await screen.findByDisplayValue('tool-model')
    await user.clear(modelInput)
    await user.type(modelInput, 'other-model')
    await user.type(screen.getByLabelText('Grund für Tool-Agent'), 'Manuelle lokale Prüfung')

    expect(screen.getByRole('button', { name: 'Freigeben' })).toBeDisabled()
    expect(waiveLLMEval).not.toHaveBeenCalled()
  })

  it('surfaces connection test validation details from the API', async () => {
    vi.mocked(testLLMConnection).mockRejectedValueOnce(
      Object.assign(new Error('Bad Request'), {
        json: { detail: 'api_base address host.containers.internal:8181 is blocked by LLM SSRF policy' },
      }),
    )
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        api_base: 'http://host.containers.internal:8181/v1',
        model_name: 'tool-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'failed',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()

    await screen.findByText('Gemeinsames Backend')
    await user.click(screen.getByRole('button', { name: 'Verbindung testen' }))

    expect(await screen.findByText(/host\.containers\.internal:8181 is blocked/)).toBeInTheDocument()
  })

  it('localizes structured connection test result codes from the API', async () => {
    vi.mocked(testLLMConnection).mockResolvedValueOnce({
      success: false,
      message: '',
      message_code: 'connection_failed',
      warning_code: 'localhost_rewritten_for_container',
    })
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        api_base: 'http://localhost:8000/v1',
        model_name: 'tool-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'failed',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()

    await screen.findByText('Gemeinsames Backend')
    await user.click(screen.getByRole('button', { name: 'Verbindung testen' }))

    expect(await screen.findByText(/Verbindung fehlgeschlagen/)).toBeInTheDocument()
    expect(screen.getByText(/localhost wurde für den Test automatisch/)).toBeInTheDocument()
  })

  it('does not call non-2xx model responses reachable', async () => {
    vi.mocked(testLLMConnection).mockResolvedValueOnce({
      success: false,
      message: 'HTTP 401',
      message_code: 'api_responded_with_status',
    })
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'openai',
        api_base: 'https://api.example/v1',
        model_name: 'tool-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'failed',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()

    await screen.findByText('Gemeinsames Backend')
    await user.click(screen.getByRole('button', { name: 'Verbindung testen' }))

    expect(await screen.findByText(/API antwortete mit Status HTTP 401/)).toBeInTheDocument()
    expect(screen.queryByText(/API erreichbar/)).not.toBeInTheDocument()
  })

  it('saves the shared backend to every managed role shown by the API', async () => {
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        api_base: 'https://llm.example/v1',
        model_name: 'shared-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'passed',
        eval_report: {},
      },
      {
        role: 'document_extract',
        backend_type: 'disabled',
        enabled: false,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['document_extract'],
        eval_status: 'untested',
        eval_report: {},
      },
      {
        role: 'markdown_extract',
        backend_type: 'disabled',
        enabled: false,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['markdown_extract'],
        eval_status: 'untested',
        eval_report: {},
      },
      {
        role: 'vision',
        backend_type: 'disabled',
        enabled: false,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['vision'],
        eval_status: 'untested',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()

    await screen.findByText('Gemeinsames Backend')
    await user.click(screen.getByLabelText('Aktiviere Dokumente'))
    await user.click(screen.getByLabelText('Aktiviere Markdown'))
    await user.click(screen.getByLabelText('Aktiviere Vision'))
    await user.type(screen.getByPlaceholderText('z. B. 32768'), '32768')
    await user.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(saveLLMRole).toHaveBeenCalledTimes(4)
    expect(saveLLMRole).toHaveBeenCalledWith(
      'tool_agent',
      expect.objectContaining({ model_name: 'shared-model', context_window: 32768, enabled: true }),
    )
    expect(saveLLMRole).toHaveBeenCalledWith(
      'document_extract',
      expect.objectContaining({ model_name: 'shared-model', context_window: 32768, enabled: true }),
    )
    expect(saveLLMRole).toHaveBeenCalledWith(
      'markdown_extract',
      expect.objectContaining({ model_name: 'shared-model', context_window: 32768, enabled: true }),
    )
    expect(saveLLMRole).toHaveBeenCalledWith(
      'vision',
      expect.objectContaining({ model_name: 'shared-model', context_window: 32768, enabled: true }),
    )
  })

  it('allows waiving a failed role from the shared backend view and omits waiver form when untested', async () => {
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        api_base: 'https://llm.example/v1',
        model_name: 'tool-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'failed',
        eval_report: { failed_cases: ['tool_call_basic'] },
      },
      {
        role: 'vision',
        backend_type: 'llama_server',
        api_base: 'https://llm.example/v1',
        model_name: 'tool-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: [],
        eval_status: 'untested',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()

    await screen.findByText('Gemeinsames Backend')
    expect(screen.getByText(/tool_call_basic/)).toBeInTheDocument()
    expect(screen.queryByLabelText('Grund für Vision')).not.toBeInTheDocument()
    await user.type(screen.getByLabelText('Grund für Tool-Agent'), 'Lokales Testmodell geprüft')
    await user.click(screen.getByRole('button', { name: 'Freigeben' }))

    expect(waiveLLMEval).toHaveBeenCalledWith('tool_agent', 'Lokales Testmodell geprüft', '8')
  })

  it('switches provider presets, shows free-tier privacy hint, and discovers models via POST with matching role', async () => {
    vi.mocked(fetchLLMModels).mockResolvedValueOnce([
      { name: 'gemini-model-a', display_name: 'Gemini A' },
      { name: 'gemini-model-b' },
    ])
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        api_base: 'http://host.containers.internal:8000/v1',
        model_name: 'local-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'untested',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()

    const providerSelect = await screen.findByLabelText('Anbieter')
    await user.selectOptions(providerSelect, 'google_ai_studio')

    expect(screen.getByDisplayValue('https://generativelanguage.googleapis.com/v1beta/openai')).toBeInTheDocument()
    expect(screen.getByText(/Hinweis zum Free Tier/)).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Modelle laden' }))
    expect(fetchLLMModels).toHaveBeenCalledWith({
      role: 'tool_agent',
      backend_type: 'openai',
      api_base: 'https://generativelanguage.googleapis.com/v1beta/openai',
      api_key: undefined,
    })
    expect(await screen.findByText('Gemini A (gemini-model-a)')).toBeInTheDocument()

    // Switching to Anthropic updates wire backend_type and URL
    await user.selectOptions(providerSelect, 'anthropic')
    expect(screen.getByDisplayValue('https://api.anthropic.com/v1')).toBeInTheDocument()
    expect(screen.queryByText(/Hinweis zum Free Tier/)).not.toBeInTheDocument()

    // Switching to Custom OpenAI clears default URL and disables test button instead of falling back to OpenAI
    await user.selectOptions(providerSelect, 'custom_openai')
    expect(screen.getByRole('button', { name: 'Verbindung testen' })).toBeDisabled()
  })

  it('fills the context window from the provider preset until the user enters a value', async () => {
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'llama_server',
        api_base: 'http://host.containers.internal:8000/v1',
        model_name: 'local-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'untested',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()

    const providerSelect = await screen.findByLabelText('Anbieter')
    const contextWindow = screen.getByLabelText('Kontextfenster') as HTMLInputElement
    expect(contextWindow.value).toBe('')

    await user.selectOptions(providerSelect, 'anthropic')
    expect(contextWindow.value).toBe('200000')

    // A preset default is replaced by the next provider's default, or cleared if it has none.
    await user.selectOptions(providerSelect, 'google_ai_studio')
    expect(contextWindow.value).toBe('1048576')
    await user.selectOptions(providerSelect, 'ollama')
    expect(contextWindow.value).toBe('')

    // A value typed by the user survives provider switches.
    await user.type(contextWindow, '24576')
    await user.selectOptions(providerSelect, 'openai')
    expect(contextWindow.value).toBe('24576')
  })

  it('discovers and discards a model on one separate form without changing the others', async () => {
    mockState.configs = mockState.configs.map(config => ({
      ...config,
      backend_type: 'llama_server',
      api_base: 'https://models.example/v1',
      model_name: 'saved-model',
      enabled: true,
    }))
    vi.mocked(fetchLLMModels).mockResolvedValueOnce([{ name: 'new-model' }])
    const user = userEvent.setup()
    renderPage()
    await enableSeparateRoles(user)
    const shared = screen.getByRole('switch', { name: 'Ein Backend für alle Rollen verwenden' })
    expect(screen.getAllByRole('textbox', { name: 'Modell' })).toHaveLength(2)
    await user.click(screen.getAllByRole('button', { name: 'Modelle laden' })[0])
    await user.selectOptions(await screen.findByRole('combobox', { name: 'Modell' }), 'new-model')
    expect(screen.getByRole('textbox', { name: 'Modell' })).toHaveValue('saved-model')
    expect(shared).toBeDisabled()

    await user.click(screen.getByRole('button', { name: 'Entwurf verwerfen und gespeicherten Stand laden' }))
    const modelInputs = screen.getAllByRole('textbox', { name: 'Modell' })
    expect(modelInputs).toHaveLength(2)
    for (const input of modelInputs) expect(input).toHaveValue('saved-model')
    expect(shared).toBeEnabled()
    expect(saveLLMRole).not.toHaveBeenCalled()
  })

  it('passes matching role with stored key to testLLMConnection from shared card', async () => {
    vi.mocked(testLLMConnection).mockResolvedValueOnce({
      success: true,
      message: 'HTTP 200',
      message_code: 'api_reachable',
    })
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'anthropic',
        api_base: 'https://api.anthropic.com/v1',
        model_name: 'claude-model',
        enabled: true,
        has_api_key: true,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'untested',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()

    await screen.findByText('Gemeinsames Backend')
    await user.click(screen.getByRole('button', { name: 'Verbindung testen' }))

    expect(testLLMConnection).toHaveBeenCalledWith({
      role: 'tool_agent',
      backend_type: 'anthropic',
      api_base: 'https://api.anthropic.com/v1',
      model_name: 'claude-model',
      api_key: undefined,
    })
  })

  it('evaluates and removes alternate models only for tool_agent', async () => {
    vi.mocked(runLLMEval).mockResolvedValueOnce({ status: 'passed', completed: true })
    vi.mocked(deleteLLMModelEval).mockResolvedValueOnce(undefined)
    mockState.configs = [
      {
        role: 'tool_agent',
        backend_type: 'openai',
        api_base: 'https://api.example/v1',
        model_name: 'primary-model',
        enabled: true,
        has_api_key: true,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['tool_calls'],
        eval_status: 'passed',
        approved_override_models: ['existing-alt'],
        eval_report: {},
      },
      {
        role: 'vision',
        backend_type: 'openai',
        api_base: 'https://vision.example/v1',
        model_name: 'vision-model',
        enabled: true,
        has_api_key: false,
        updated_at: '2026-05-12T00:00:00Z',
        capability_flags: ['vision'],
        eval_status: 'passed',
        eval_report: {},
      },
    ]
    const user = userEvent.setup()
    renderPage()

    // Separate roles active automatically since vision uses a different endpoint.
    const toggles = await screen.findAllByRole('button', { name: /Freigegebene Alternativmodelle für Nutzer/ })
    expect(toggles).toHaveLength(1)

    await user.click(toggles[0])
    expect(screen.getByText('existing-alt')).toBeInTheDocument()

    await user.type(screen.getByLabelText('Alternativmodell'), 'new-alt')
    await user.click(screen.getByRole('button', { name: 'Alternativmodell evaluieren & freigeben' }))
    expect(screen.getByRole('spinbutton', { name: 'Anfragen pro Minute' })).toHaveValue(5)
    await user.click(screen.getByRole('button', { name: 'Tests starten' }))
    expect(runLLMEval).toHaveBeenCalledWith(
      'tool_agent',
      expect.objectContaining({ model_name: 'new-alt', revision: '8', rpm: 5 }),
    )

    await user.click(screen.getByRole('button', { name: 'Entfernen' }))
    expect(deleteLLMModelEval).toHaveBeenCalledWith('tool_agent', 'existing-alt', '8')
  })
})

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => {
    resolve = done
  })
  return { resolve, promise }
}

describe('evaluation workflow', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
    vi.clearAllMocks()
    mockState.configs = ['vision', 'markdown_extract', 'document_extract', 'tool_agent'].map((role, index) => ({
      role,
      revision: String(index + 1),
      backend_type: 'llama_server',
      api_base: 'https://models.example/v1',
      enabled: role !== 'markdown_extract',
      model_name: 'model',
      eval_status: 'passed',
      has_api_key: false,
      eval_report: {},
      capability_flags: [],
    }))
  })

  async function begin(user: ReturnType<typeof userEvent.setup>) {
    await user.click(await screen.findByRole('button', { name: 'Evaluierung starten' }))
    await user.click(screen.getByRole('button', { name: 'Tests starten' }))
  }

  it('uses only current alternate evaluations after reload while retaining legacy results', async () => {
    const tool = mockState.configs.find(config => config.role === 'tool_agent')
    tool.approved_override_models = [' approved ', 'approved', '  ']
    tool.eval_report.model_evals = [
      { identity: { model_name: 'approved' }, status: 'passed', is_current: true, reasoning_effort_omitted: true },
      { identity: { model_name: 'approved' }, status: 'passed', is_current: false },
      { identity: { model_name: 'rejected' }, status: 'failed', is_current: true },
      { identity: { model_name: 'rejected' }, status: 'passed', is_current: false, reasoning_effort_omitted: true },
      { identity: { model_name: 'outdated' }, status: 'failed', is_current: false, reasoning_effort_omitted: true },
      { model_name: 'legacy', status: 'failed' },
    ]
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByRole('button', { name: /Freigegebene Alternativmodelle für Nutzer/ }))
    const row = (model: string) => screen.getByText(model).closest('li')!
    expect(row('rejected')).toHaveTextContent('Fehlgeschlagen')
    expect(row('outdated')).toHaveTextContent('Veraltet')
    expect(row('legacy')).toHaveTextContent('Fehlgeschlagen')
    expect(screen.getAllByText('approved')).toHaveLength(1)
    expect(row('approved')).toHaveTextContent('Freigegeben')
    expect(row('approved')).toHaveTextContent(/Modellstandard/)
    expect(screen.getAllByText(/Modellstandard\./)).toHaveLength(1)
  })

  it('stops after a reasoning-only response and reports the missing visible answer', async () => {
    vi.mocked(runLLMEval).mockResolvedValueOnce({
      status: 'interrupted',
      completed: false,
      code: 'reasoning_no_output',
    })
    const user = userEvent.setup()
    renderPage()
    await begin(user)
    expect(await screen.findByText(/keine sichtbare Antwort/)).toBeInTheDocument()
    expect(screen.queryByText(/Tokenlimit/)).not.toBeInTheDocument()
    expect(runLLMEval).toHaveBeenCalledOnce()
  })

  it('uses the selected active roles in display order, never overlaps requests and stops at a rate limit', async () => {
    const first = deferred<LLMEvalResult>()
    const next = deferred<LLMEvalResult>()
    vi.mocked(runLLMEval).mockReturnValueOnce(first.promise).mockReturnValueOnce(next.promise)
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByRole('button', { name: 'Evaluierung starten' }))
    expect(screen.getAllByRole('checkbox')).toHaveLength(3)
    expect(screen.queryByRole('checkbox', { name: /Markdown/ })).not.toBeInTheDocument()
    expect(screen.getByText(/14 Testfälle.*42 Anfragen/)).toBeInTheDocument()
    const rpm = screen.getByRole('spinbutton', { name: 'Anfragen pro Minute' })
    expect(rpm).toHaveValue(0)
    await user.clear(rpm)
    await user.type(rpm, '601')
    expect(screen.getByRole('button', { name: 'Tests starten' })).toBeDisabled()
    await user.clear(rpm)
    await user.type(rpm, '15')
    await user.dblClick(screen.getByRole('button', { name: 'Tests starten' }))
    expect(runLLMEval).toHaveBeenCalledOnce()
    expect(runLLMEval).toHaveBeenCalledWith('tool_agent', expect.objectContaining({ revision: '4', rpm: 15 }))
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
    expect(screen.getByRole('switch', { name: 'Ein Backend für alle Rollen verwenden' })).toBeDisabled()
    act(() =>
      vi.mocked(runLLMEval).mock.calls[0][1].onProgress({
        type: 'progress',
        role: 'tool_agent',
        finished: 3,
        total: 12,
        attempts: 5,
        phase: 'running',
        case_id: 'canonical',
      }),
    )
    expect(screen.getByText(/Fall 4 von 12/)).toBeInTheDocument()
    expect(runLLMEval).toHaveBeenCalledOnce()
    mockState.configs[2].revision = '21'
    await act(async () =>
      first.resolve({ status: 'failed', completed: true, failed_cases: ['test_case'], reasoning_effort_omitted: true }),
    )
    expect(runLLMEval).toHaveBeenCalledTimes(2)
    expect(runLLMEval).toHaveBeenLastCalledWith('document_extract', expect.objectContaining({ revision: '3', rpm: 15 }))
    await act(async () =>
      next.resolve({ status: 'interrupted', completed: false, code: 'rate_limited', retry_after_s: 42 }),
    )
    await waitFor(() => expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled())
    expect(screen.getByText(/42 s/)).toBeInTheDocument()
    expect(screen.getByText('Übersprungen')).toBeInTheDocument()
    expect(screen.getByText(/test_case/)).toBeInTheDocument()
    expect(screen.getByText(/Modellstandard\./)).toBeInTheDocument()
    expect(fetchLLMConfig).toHaveBeenCalledTimes(2)
    expect(runLLMEval).toHaveBeenCalledTimes(2)
  })

  it('can select one active role, abort, restart and ignore late success from the previous request', async () => {
    const late = deferred<LLMEvalResult>()
    vi.mocked(runLLMEval).mockReturnValueOnce(late.promise).mockResolvedValueOnce({ status: 'passed', completed: true })
    const user = userEvent.setup()
    renderPage()
    await begin(user)
    const signal = vi.mocked(runLLMEval).mock.calls[0][1].signal
    await user.click(screen.getByRole('button', { name: 'Evaluierung abbrechen' }))
    expect(signal.aborted).toBe(true)
    expect(screen.getAllByText('Übersprungen')).toHaveLength(2)
    await user.click(screen.getByRole('button', { name: 'Evaluierung starten' }))
    await user.click(screen.getByRole('checkbox', { name: /Tool-Agent/ }))
    await user.click(screen.getByRole('checkbox', { name: /Dokumente/ }))
    expect(screen.getByText(/1 Testfall mit bis zu 3 Versuchen/)).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Tests starten' }))
    expect(runLLMEval).toHaveBeenCalledTimes(2)
    expect(runLLMEval).toHaveBeenLastCalledWith('vision', expect.objectContaining({ revision: '1' }))
    await act(async () => late.resolve({ status: 'failed', completed: true }))
    expect(runLLMEval).toHaveBeenCalledTimes(2)
    expect(screen.getByText('Bestanden')).toBeInTheDocument()
    expect(screen.queryByText('Nicht bestanden')).not.toBeInTheDocument()
  })

  it('aborts on unmount and never launches subsequent roles', async () => {
    const pending = deferred<LLMEvalResult>()
    vi.mocked(runLLMEval).mockReturnValueOnce(pending.promise)
    const user = userEvent.setup()
    const page = renderPage()
    await begin(user)
    page.unmount()
    expect(vi.mocked(runLLMEval).mock.calls[0][1].signal.aborted).toBe(true)
    await act(async () => pending.resolve({ status: 'passed', completed: true }))
    expect(runLLMEval).toHaveBeenCalledOnce()
  })

  it('requires every active role to match a forced shared draft, including reasoning effort', async () => {
    mockState.configs[0].reasoning_effort = 'high'
    const user = userEvent.setup()
    renderPage()
    const toggle = await screen.findByRole('switch', { name: 'Ein Backend für alle Rollen verwenden' })
    expect(toggle).not.toBeChecked()
    await user.click(toggle)
    expect(screen.getByRole('button', { name: 'Evaluierung starten' })).toBeDisabled()
    await user.selectOptions(screen.getByLabelText('Denkaufwand'), 'medium')
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(saveLLMRole).toHaveBeenCalledTimes(4)
    for (const config of mockState.configs) {
      expect(saveLLMRole).toHaveBeenCalledWith(
        config.role,
        expect.objectContaining({ reasoning_effort: 'medium', revision: config.revision }),
      )
    }
    expect(runLLMEval).not.toHaveBeenCalled()
  })

  it('keeps unsaved settings on other cards across evaluation refreshes and clears a typed key on destination change', async () => {
    mockState.configs = [mockState.configs[0], mockState.configs[3]]
    mockState.configs[0].model_name = 'vision-model'
    vi.mocked(runLLMEval).mockRejectedValueOnce(new Error('private technical details'))
    const user = userEvent.setup()
    renderPage()
    const vision = await screen.findByDisplayValue('vision-model')
    await user.type(vision, '-draft')
    const key = screen.getAllByPlaceholderText('sk-...')[1]
    await user.type(key, 'test-value')
    await user.click(screen.getAllByRole('button', { name: 'Evaluierung starten' })[0])
    mockState.configs[1].revision = '9'
    await user.click(screen.getByRole('button', { name: 'Tests starten' }))
    expect(await screen.findByText(/Ergebnis unklar/)).toBeInTheDocument()
    expect(screen.queryByText(/private technical/)).not.toBeInTheDocument()
    expect(vision).toHaveValue('vision-model-draft')
    expect(key).toHaveValue('test-value')
    await user.type(screen.getAllByDisplayValue('https://models.example/v1')[1], '/other')
    expect(key).toHaveValue('')
  })

  it('waits for all role writes, keeps the failed draft and requires discarding a conflicting revision', async () => {
    mockState.configs = [mockState.configs[0], mockState.configs[3]]
    const pending = deferred<LLMSaveResult>()
    vi.mocked(saveLLMRole)
      .mockReturnValueOnce(pending.promise)
      .mockRejectedValueOnce(Object.assign(new Error('conflict'), { status: 409 }))
    const user = userEvent.setup()
    renderPage()
    await user.type(await screen.findByDisplayValue('model'), '-edited')
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(fetchLLMConfig).toHaveBeenCalledOnce()
    expect(saveLLMRole).toHaveBeenCalledWith(
      'vision',
      expect.objectContaining({ model_name: 'model-edited', revision: '1' }),
    )
    expect(screen.getByRole('button', { name: 'Evaluierung starten' })).toBeDisabled()
    mockState.configs[0] = { ...mockState.configs[0], model_name: 'other', revision: '12' }
    mockState.configs[1] = { ...mockState.configs[1], model_name: 'model-edited', revision: '5' }
    await act(async () => pending.resolve({ status: 'saved' }))
    await waitFor(() => expect(screen.getAllByDisplayValue('model-edited')).toHaveLength(2))
    expect(fetchLLMConfig).toHaveBeenCalledTimes(2)
    expect(screen.getByText('Einstellungen gespeichert')).toBeInTheDocument()
    const vision = within(screen.getByRole('switch', { name: 'Aktiviere Vision' }).closest('fieldset')!)
    expect(vision.getByRole('button', { name: 'Speichern' })).toBeDisabled()
    expect(vision.getByRole('button', { name: 'Evaluierung starten' })).toBeDisabled()
    expect(screen.getByRole('switch', { name: 'Ein Backend für alle Rollen verwenden' })).toBeDisabled()
    await user.click(vision.getByRole('button', { name: /Entwurf verwerfen/ }))
    expect(screen.getByDisplayValue('other')).toBeInTheDocument()
    expect(screen.getByDisplayValue('model-edited')).toBeInTheDocument()
    expect(saveLLMRole).toHaveBeenCalledTimes(2)
  })
})
