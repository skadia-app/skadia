import type { TFunction } from 'i18next'
import type { LLMAPIKeyState, LLMBackendType, LLMSystemConfig, ReasoningEffort } from '@/api/llmSettings'

export const ROLE_ORDER = ['tool_agent', 'document_extract', 'markdown_extract', 'vision']

export type ProviderPresetId =
  | 'ollama'
  | 'llama_server'
  | 'google_ai_studio'
  | 'anthropic'
  | 'openai'
  | 'openrouter'
  | 'groq'
  | 'mistral'
  | 'deepseek'
  | 'custom_openai'

interface ProviderPreset {
  id: ProviderPresetId
  labelKey: string
  backendType: Exclude<LLMBackendType, 'disabled'>
  defaultUrl: string
  // Only set where all current models of the provider offer at least this window.
  defaultContextWindow?: number
  modelPlaceholder: string
  requiresApiKey: boolean
  freeTierPrivacyHint?: boolean
}

export const PROVIDER_PRESETS: ProviderPreset[] = [
  {
    id: 'ollama',
    labelKey: 'llmSettings.presets.ollama',
    backendType: 'ollama',
    defaultUrl: 'http://ollama:11434/v1',
    modelPlaceholder: 'qwen3:8b',
    requiresApiKey: false,
  },
  {
    id: 'llama_server',
    labelKey: 'llmSettings.presets.llamaServer',
    backendType: 'llama_server',
    defaultUrl: 'http://host.containers.internal:8000/v1',
    modelPlaceholder: 'model.gguf',
    requiresApiKey: false,
  },
  {
    id: 'google_ai_studio',
    labelKey: 'llmSettings.presets.googleAiStudio',
    backendType: 'openai',
    defaultUrl: 'https://generativelanguage.googleapis.com/v1beta/openai',
    defaultContextWindow: 1048576,
    modelPlaceholder: 'gemini-...',
    requiresApiKey: true,
    freeTierPrivacyHint: true,
  },
  {
    id: 'anthropic',
    labelKey: 'llmSettings.presets.anthropic',
    backendType: 'anthropic',
    defaultUrl: 'https://api.anthropic.com/v1',
    defaultContextWindow: 200000,
    modelPlaceholder: 'claude-...',
    requiresApiKey: true,
  },
  {
    id: 'openai',
    labelKey: 'llmSettings.presets.openai',
    backendType: 'openai',
    defaultUrl: 'https://api.openai.com/v1',
    defaultContextWindow: 128000,
    modelPlaceholder: 'gpt-...',
    requiresApiKey: true,
  },
  {
    id: 'openrouter',
    labelKey: 'llmSettings.presets.openrouter',
    backendType: 'openai',
    defaultUrl: 'https://openrouter.ai/api/v1',
    modelPlaceholder: 'provider/model',
    requiresApiKey: true,
    freeTierPrivacyHint: true,
  },
  {
    id: 'groq',
    labelKey: 'llmSettings.presets.groq',
    backendType: 'openai',
    defaultUrl: 'https://api.groq.com/openai/v1',
    modelPlaceholder: 'model-id',
    requiresApiKey: true,
    freeTierPrivacyHint: true,
  },
  {
    id: 'mistral',
    labelKey: 'llmSettings.presets.mistral',
    backendType: 'openai',
    defaultUrl: 'https://api.mistral.ai/v1',
    modelPlaceholder: 'mistral-...',
    requiresApiKey: true,
  },
  {
    id: 'deepseek',
    labelKey: 'llmSettings.presets.deepseek',
    backendType: 'openai',
    defaultUrl: 'https://api.deepseek.com/v1',
    modelPlaceholder: 'deepseek-...',
    requiresApiKey: true,
  },
  {
    id: 'custom_openai',
    labelKey: 'llmSettings.presets.customOpenai',
    backendType: 'openai',
    defaultUrl: '',
    modelPlaceholder: 'model-id',
    requiresApiKey: false,
  },
]

const PRESETS_BY_ID = new Map(PROVIDER_PRESETS.map(preset => [preset.id, preset]))
export const KNOWN_DEFAULT_URLS = new Set(
  PROVIDER_PRESETS.map(preset => preset.defaultUrl).filter(url => url.length > 0),
)

const KNOWN_DEFAULT_CONTEXT_WINDOWS = new Set(
  PROVIDER_PRESETS.map(preset => preset.defaultContextWindow).filter((value): value is number => value !== undefined),
)

// Returns the context window input to use after a provider switch, or null to keep the
// current input. A value counts as user-entered unless it is empty or a preset default.
export function contextWindowAfterPresetChange(current: string, next: ProviderPreset): string | null {
  const trimmed = current.trim()
  if (trimmed !== '' && !KNOWN_DEFAULT_CONTEXT_WINDOWS.has(Number(trimmed))) return null
  return contextWindowToInput(next.defaultContextWindow)
}

function detectPreset(backendType?: string, apiBase?: string): ProviderPresetId {
  switch (backendType) {
    case 'ollama':
      return 'ollama'
    case 'llama_server':
      return 'llama_server'
    case 'anthropic':
      return 'anthropic'
    case 'openai': {
      const host = extractHostnameLower(apiBase)
      if (host === 'generativelanguage.googleapis.com') return 'google_ai_studio'
      if (host === 'api.openai.com') return 'openai'
      if (host === 'openrouter.ai') return 'openrouter'
      if (host === 'api.groq.com') return 'groq'
      if (host === 'api.mistral.ai') return 'mistral'
      if (host === 'api.deepseek.com') return 'deepseek'
      return 'custom_openai'
    }
    default:
      return 'llama_server'
  }
}

function extractHostnameLower(apiBase?: string | null): string {
  const trimmed = (apiBase || '').trim()
  if (!trimmed) return ''
  try {
    return new URL(trimmed).hostname.toLowerCase()
  } catch {
    return ''
  }
}

export function getPreset(id: ProviderPresetId): ProviderPreset {
  return PRESETS_BY_ID.get(id) ?? PROVIDER_PRESETS[1]
}

function contextWindowToInput(value?: number | null): string {
  return typeof value === 'number' && Number.isFinite(value) ? String(value) : ''
}

export function parseContextWindowInput(value: string): number | null {
  const trimmed = value.trim()
  if (!trimmed) return null
  return Number(trimmed)
}

export const CONTEXT_WINDOW_MIN = 1024
export const CONTEXT_WINDOW_MAX = 2000000

export function validateContextWindowInput(value: string, t: TFunction): string | null {
  const parsed = parseContextWindowInput(value)
  if (parsed === null) return null
  if (!Number.isInteger(parsed) || parsed < CONTEXT_WINDOW_MIN || parsed > CONTEXT_WINDOW_MAX) {
    return t('llmSettings.validation.contextWindow', { min: CONTEXT_WINDOW_MIN, max: CONTEXT_WINDOW_MAX })
  }
  return null
}

export function isManagedRole(config: LLMSystemConfig): boolean {
  return ROLE_ORDER.includes(config.role)
}

export function sameConnection(a?: LLMSystemConfig, b?: LLMSystemConfig): boolean {
  if (!a || !b) return false
  return (
    a.backend_type === b.backend_type &&
    (a.api_base || '') === (b.api_base || '') &&
    (a.model_name || '') === (b.model_name || '') &&
    (a.context_window ?? null) === (b.context_window ?? null) &&
    (a.reasoning_effort ?? null) === (b.reasoning_effort ?? null) &&
    a.has_api_key === b.has_api_key
  )
}

export function findMatchingStoredKeyRole(
  roles: LLMSystemConfig[],
  backend: string,
  apiBase: string,
  fallbackRole: string,
): string {
  const trimmedBase = apiBase.trim()
  const match = roles.find(
    role => role.has_api_key && role.backend_type === backend && (role.api_base || '').trim() === trimmedBase,
  )
  return match?.role ?? fallbackRole
}

export interface Draft {
  base: LLMSystemConfig[]
  presetId: ProviderPresetId
  backend: LLMBackendType
  apiBase: string
  modelName: string
  contextWindow: string
  effort: ReasoningEffort
  apiKey: string
  apiKeyState: LLMAPIKeyState
  enabledByRole: Record<string, boolean>
}

export function fromSaved(roles: LLMSystemConfig[]): Draft {
  const primary = roles.find(role => role.enabled) ?? roles[0]
  return {
    base: roles,
    presetId: detectPreset(primary.backend_type, primary.api_base),
    backend: primary.backend_type,
    apiBase: primary.api_base ?? '',
    modelName: primary.model_name ?? '',
    contextWindow: contextWindowToInput(primary.context_window),
    effort: primary.reasoning_effort ?? null,
    apiKey: '',
    apiKeyState: 'unchanged',
    enabledByRole: Object.fromEntries(roles.map(role => [role.role, role.enabled])),
  }
}

export function matchesSaved(draft: Draft, roles: LLMSystemConfig[]) {
  const primary = roles.find(role => role.enabled)
  return (
    draft.apiKeyState === 'unchanged' &&
    roles.every(
      role =>
        draft.enabledByRole[role.role] === role.enabled &&
        (!role.enabled ||
          (draft.backend === role.backend_type &&
            draft.apiBase === (role.api_base ?? '') &&
            draft.modelName === (role.model_name ?? '') &&
            draft.contextWindow === contextWindowToInput(role.context_window) &&
            draft.effort === (role.reasoning_effort ?? null) &&
            role.has_api_key === primary?.has_api_key)),
    )
  )
}
