import { useId, useState } from 'react'
import { EvaluationSummary, failedCasesFromReport, type LLMOperations, useLLMOperations } from './LLMEvaluation'
import Toggle from '@/components/Toggle'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import {
  fetchLLMConfig,
  saveLLMRole,
  fetchLLMModels,
  testLLMConnection,
  deleteLLMModelEval,
  waiveLLMEval,
  type LLMBackendType,
  type LLMModelInfo,
  type LLMSystemConfig,
  type LLMTestResult,
  type LLMAPIKeyState,
  type ReasoningEffort,
} from '@/api/llmSettings'
import { fetchEnrichmentSettings, updateEnrichmentSettings } from '@/api/enrichment'
import LLMWriteTrustLimit from '@/components/LLMWriteTrustLimit'
import type { EnrichmentSettings } from '@/api/types'

const ROLE_ORDER = ['tool_agent', 'document_extract', 'markdown_extract', 'vision']
const MANAGED_ROLE_KEYS = new Set(ROLE_ORDER)
const EVAL_STATUS_KEYS = new Set(['passed', 'waived', 'failed', 'untested', 'unknown'])

type ProviderPresetId =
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

const PROVIDER_PRESETS: ProviderPreset[] = [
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
const KNOWN_DEFAULT_URLS = new Set(PROVIDER_PRESETS.map(preset => preset.defaultUrl).filter(url => url.length > 0))

const KNOWN_DEFAULT_CONTEXT_WINDOWS = new Set(
  PROVIDER_PRESETS.map(preset => preset.defaultContextWindow).filter((value): value is number => value !== undefined),
)

// Returns the context window input to use after a provider switch, or null to keep the
// current input. A value counts as user-entered unless it is empty or a preset default.
function contextWindowAfterPresetChange(current: string, next: ProviderPreset): string | null {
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

function getPreset(id: ProviderPresetId): ProviderPreset {
  return PRESETS_BY_ID.get(id) ?? PROVIDER_PRESETS[1]
}

const CONTEXT_WINDOW_MIN = 1024
const CONTEXT_WINDOW_MAX = 2000000

function contextWindowToInput(value?: number | null): string {
  return typeof value === 'number' && Number.isFinite(value) ? String(value) : ''
}

function parseContextWindowInput(value: string): number | null {
  const trimmed = value.trim()
  if (!trimmed) return null
  return Number(trimmed)
}

function getRoleLabel(role: string, t: TFunction): string {
  if (MANAGED_ROLE_KEYS.has(role)) return t(`llmSettings.roles.${role}.label`)
  return t('llmSettings.roles.custom.label', { role })
}

function getRoleDescription(role: string, t: TFunction): string {
  if (MANAGED_ROLE_KEYS.has(role)) return t(`llmSettings.roles.${role}.description`)
  return t('llmSettings.roles.custom.description')
}

function validateContextWindowInput(value: string, t: TFunction): string | null {
  const parsed = parseContextWindowInput(value)
  if (parsed === null) return null
  if (!Number.isInteger(parsed) || parsed < CONTEXT_WINDOW_MIN || parsed > CONTEXT_WINDOW_MAX) {
    return t('llmSettings.validation.contextWindow', { min: CONTEXT_WINDOW_MIN, max: CONTEXT_WINDOW_MAX })
  }
  return null
}

function evalStatusLabel(status: LLMSystemConfig['eval_status'] | string | undefined, t: TFunction): string {
  const key = status && EVAL_STATUS_KEYS.has(status) ? status : 'unknown'
  return t(`llmSettings.evalStatus.${key}`)
}

function isManagedRole(config: LLMSystemConfig): boolean {
  return ROLE_ORDER.includes(config.role)
}

function sameConnection(a?: LLMSystemConfig, b?: LLMSystemConfig): boolean {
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

function findMatchingStoredKeyRole(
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

function assessmentWriteError(err: unknown, t: TFunction) {
  return t(
    (err as { status?: number } | null)?.status === 409
      ? 'llmSettings.run.config_changed'
      : 'llmSettings.run.storage_error',
  )
}

function mutationErrorMessage(err: unknown, t: TFunction): string {
  if (err && typeof err === 'object') {
    if ((err as { status?: number }).status === 409) return t('llmSettings.run.config_changed')
    const json = (err as { json?: Record<string, unknown> }).json
    const jsonMessage = json?.message
    if (typeof jsonMessage === 'string' && jsonMessage.trim()) return jsonMessage
    const jsonDetail = json?.detail
    if (typeof jsonDetail === 'string' && jsonDetail.trim()) return jsonDetail
    const status = (err as { status?: number }).status
    const body = (err as { body?: string }).body
    if (status === 500 && typeof body === 'string' && body.trim() === '') {
      return t('llmSettings.errors.emptyProxyResponse')
    }
  }
  if (err instanceof Error && err.message.trim()) return err.message
  return t('common.unknownError')
}

function llmTestMessage(result: LLMTestResult, t: TFunction): string {
  const detail = result.message.trim()
  switch (result.message_code) {
    case 'api_reachable':
      return t('llmSettings.connectionTest.messages.apiReachable', { detail })
    case 'api_responded_with_status':
      return t('llmSettings.connectionTest.messages.apiRespondedWithStatus', { detail })
    case 'redirect_not_followed':
      return t('llmSettings.connectionTest.messages.redirectNotFollowed', { detail })
    case 'connection_failed':
      return detail
        ? t('llmSettings.connectionTest.messages.connectionFailedWithDetail', { detail })
        : t('llmSettings.connectionTest.messages.connectionFailed')
    case 'invalid_url':
      return detail
        ? t('llmSettings.connectionTest.messages.invalidUrlWithDetail', { detail })
        : t('llmSettings.connectionTest.messages.invalidUrl')
    case 'unknown_backend_type':
      return t('llmSettings.connectionTest.messages.unknownBackendType')
    default:
      return detail
  }
}

function llmTestWarning(result: LLMTestResult, t: TFunction): string | null {
  switch (result.warning_code) {
    case 'localhost_rewritten_for_container':
      return t('llmSettings.connectionTest.warnings.localhostRewrittenForContainer')
    default:
      return result.warning?.trim() || null
  }
}

function OcrPromptsSection() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [localPrompts, setLocalPrompts] = useState<Record<string, string>>({})

  const { data: settings } = useQuery({
    queryKey: ['enrichment-settings'],
    queryFn: fetchEnrichmentSettings,
  })

  const mut = useMutation({
    mutationFn: (patch: Partial<EnrichmentSettings>) => updateEnrichmentSettings(patch),
    onSuccess: updated => queryClient.setQueryData(['enrichment-settings'], updated),
  })

  if (!settings) return null

  const fields = [
    { key: 'ocr_invoice_prompt' as const, label: t('llmSettings.ocr.invoice') },
    { key: 'ocr_gear_prompt' as const, label: t('llmSettings.ocr.gearDocuments') },
  ]

  return (
    <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6 space-y-4">
      <div>
        <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">{t('llmSettings.ocr.title')}</h2>
        <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">{t('llmSettings.ocr.description')}</p>
      </div>
      {fields.map(({ key, label }) => (
        <div key={key} className="space-y-2">
          <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">{label}</h3>
          <textarea
            value={localPrompts[key] ?? settings[key] ?? ''}
            placeholder={t('llmSettings.ocr.placeholder')}
            onChange={e => setLocalPrompts(prev => ({ ...prev, [key]: e.target.value }))}
            onBlur={e => {
              const val = e.target.value || null
              if (val !== (settings[key] ?? null)) {
                mut.mutate({ [key]: val })
              }
              setLocalPrompts(prev => {
                const next = { ...prev }
                delete next[key]
                return next
              })
            }}
            rows={6}
            className="w-full text-sm font-mono bg-neutral-50 dark:bg-neutral-900 border border-neutral-300 dark:border-neutral-700 rounded-lg p-3 resize-y text-neutral-900 dark:text-neutral-100 focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
          />
          {settings[key] && (
            <button
              onClick={() => mut.mutate({ [key]: null })}
              className="cursor-pointer text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 transition-colors"
            >
              {t('settings.adminSystem.actions.reset')}
            </button>
          )}
        </div>
      ))}
    </section>
  )
}

interface Draft {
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

function fromSaved(roles: LLMSystemConfig[]): Draft {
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

function matchesSaved(draft: Draft, roles: LLMSystemConfig[]) {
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

type SaveFeedback = { saved: true; warning?: string } | { saved: false; error: string; conflict: boolean }

export default function LLMSettingsPage() {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const [separateRolesOverride, setSeparateRolesOverride] = useState<boolean | null>(null)
  const [edits, setEdits] = useState<Record<string, Draft>>({})
  const [feedback, setFeedback] = useState<Record<string, SaveFeedback>>({})
  const {
    data: configs = [],
    isLoading,
    isError,
  } = useQuery({
    queryKey: ['llm-config'],
    queryFn: fetchLLMConfig,
    refetchOnMount: 'always',
  })
  async function refresh() {
    await Promise.all([
      qc.invalidateQueries({ queryKey: ['llm-config'] }),
      qc.invalidateQueries({ queryKey: ['user-llm-options'] }),
      qc.invalidateQueries({ queryKey: ['ml-user-settings', 'chat-profile-defaults'] }),
    ])
  }
  const operations = useLLMOperations(refresh)
  const locked = operations.busy || !!operations.dialog
  if (isLoading) {
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('common.loading')}</div>
  }
  const roles = configs.filter(isManagedRole).sort((a, b) => ROLE_ORDER.indexOf(a.role) - ROLE_ORDER.indexOf(b.role))
  const primary = roles.find(role => role.enabled)
  const separate = separateRolesOverride ?? roles.some(role => role.enabled && !sameConnection(role, primary))

  function clearFeedback(group: LLMSystemConfig[], clearErrors: boolean) {
    setFeedback(current => {
      const next = { ...current }
      for (const { role } of group) {
        if (clearErrors || next[role]?.saved) delete next[role]
      }
      return next
    })
  }

  function save(key: string, draft: Draft) {
    void operations.perform(async () => {
      const results = await Promise.allSettled(
        draft.base.map(({ role, revision }) =>
          saveLLMRole(role, {
            revision,
            backend_type: draft.backend,
            api_base: draft.apiBase || undefined,
            model_name: draft.modelName || undefined,
            context_window: parseContextWindowInput(draft.contextWindow),
            reasoning_effort: draft.effort,
            api_key: draft.apiKeyState === 'set' ? draft.apiKey : undefined,
            api_key_state: draft.apiKeyState,
            enabled: draft.enabledByRole[role],
          }),
        ),
      )
      const outcomes: Record<string, SaveFeedback> = {}
      const failed: Record<string, Draft> = {}
      results.forEach((result, index) => {
        const config = draft.base[index]
        if (result.status === 'fulfilled') {
          outcomes[config.role] = { saved: true, warning: result.value?.warning }
        } else {
          outcomes[config.role] = {
            saved: false,
            error: mutationErrorMessage(result.reason, t),
            conflict: result.reason?.status === 409,
          }
          failed[config.role] = { ...draft, base: [config] }
        }
      })
      // A partial save has no single shared revision or key state. Split
      // the form so each failed draft keeps its exact original precondition.
      const partial = Object.keys(failed).length > 0 && Object.keys(failed).length < results.length
      if (partial) setSeparateRolesOverride(true)
      setFeedback(current => ({ ...current, ...outcomes }))
      setEdits(current => {
        const next = { ...current }
        delete next[key]
        if (partial) return { ...next, ...failed }
        if (Object.keys(failed).length) next[key] = draft
        return next
      })
    })
  }

  return (
    <div className="space-y-6">
      <div>
        <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">{t('llmSettings.title')}</h2>
        <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">{t('llmSettings.description')}</p>
      </div>

      <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-5">
        <div className="flex items-start justify-between gap-4">
          <div>
            <h3 className="font-medium text-neutral-900 dark:text-neutral-100">
              {t('llmSettings.sharedToggle.title')}
            </h3>
            <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">
              {t('llmSettings.sharedToggle.description')}
            </p>
          </div>
          <Toggle
            checked={!separate}
            disabled={locked || Object.keys(edits).length > 0}
            onChange={checked => setSeparateRolesOverride(!checked)}
            aria-label={t('llmSettings.sharedToggle.ariaLabel')}
          />
        </div>
      </section>

      {isError && (
        <div role="alert" className="text-sm text-rose-600">
          {t('llmSettings.run.loadError')}{' '}
          <button type="button" className="text-accent-DEFAULT hover:underline" disabled={locked} onClick={refresh}>
            {t('common.retry')}
          </button>
        </div>
      )}
      <div className="space-y-4">
        {(separate ? roles.map(role => [role]) : roles.length ? [roles] : []).map(group => {
          const key = separate ? group[0].role : 'shared'
          return (
            <div key={key} className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-5">
              <fieldset disabled={locked || isError} className="min-w-0">
                <LLMConfigCard
                  roles={group}
                  shared={!separate}
                  hasDraft={!!edits[key]}
                  operations={operations}
                  draft={edits[key] ?? fromSaved(group)}
                  feedback={feedback}
                  onEdit={draft => {
                    setSeparateRolesOverride(separate)
                    setEdits(current => {
                      const next = { ...current }
                      if (draft) next[key] = draft
                      else delete next[key]
                      return next
                    })
                    clearFeedback(group, !draft)
                  }}
                  onSave={draft => save(key, draft)}
                />
              </fieldset>
              <EvaluationSummary operations={operations} roles={group} />
            </div>
          )
        })}
      </div>
      <fieldset disabled={locked} className="min-w-0 space-y-6">
        <LLMWriteTrustLimit />
        <OcrPromptsSection />
      </fieldset>
      {operations.dialog}
    </div>
  )
}

interface AlternateModelEntry {
  modelName: string
  state: 'approved' | 'failed' | 'stale'
  effortOmitted?: boolean
}

function collectAlternateModelEntries(config: LLMSystemConfig | undefined): AlternateModelEntry[] {
  if (!config) return []
  const savedPrimary = (config.model_name ?? '').trim()
  const approvedSet = new Set((config.approved_override_models ?? []).map(m => m.trim()).filter(Boolean))
  const byName = new Map<string, AlternateModelEntry>()
  for (const name of approvedSet) {
    byName.set(name, { modelName: name, state: 'approved' })
  }
  const rawList = Array.isArray(config.eval_report?.model_evals)
    ? (config.eval_report.model_evals as Record<string, unknown>[])
    : []
  const currentNames = new Set<string>()
  for (const item of rawList) {
    const identity =
      item && typeof item.identity === 'object' && item.identity !== null
        ? (item.identity as Record<string, unknown>)
        : undefined
    const rawName =
      (typeof item?.model_name === 'string' && item.model_name.trim()) ||
      (typeof identity?.model_name === 'string' && identity.model_name.trim()) ||
      ''
    if (!rawName || rawName === savedPrimary) continue
    // Keep outdated models removable without letting another configuration's
    // result override the current one. Older APIs did not identify current rows.
    if (item.is_current === false) {
      if (!byName.has(rawName)) byName.set(rawName, { modelName: rawName, state: 'stale' })
      continue
    }
    if (item.is_current === true) currentNames.add(rawName)
    else if (currentNames.has(rawName)) continue
    byName.set(rawName, {
      modelName: rawName,
      state: approvedSet.has(rawName) ? 'approved' : item.status === 'failed' ? 'failed' : 'stale',
      effortOmitted: item.is_current === true && item.reasoning_effort_omitted === true,
    })
  }
  return Array.from(byName.values()).sort((a, b) => a.modelName.localeCompare(b.modelName))
}

function ToolAgentAlternateModelsSection({
  config,
  primaryModel,
  discoveredModels,
  enabled,
  isDirty,
  operations,
}: {
  config: LLMSystemConfig | undefined
  primaryModel: string
  discoveredModels: LLMModelInfo[]
  enabled: boolean
  isDirty: boolean
  operations: LLMOperations
}) {
  const { t } = useTranslation()
  const inputID = useId()
  const datalistID = useId()
  const [open, setOpen] = useState(false)
  const [candidate, setCandidate] = useState('')
  const [deletingModel, setDeletingModel] = useState<string | null>(null)
  const [feedback, setFeedback] = useState<string | null>(null)

  const entries = collectAlternateModelEntries(config)
  const approvedCount = entries.filter(e => e.state === 'approved').length
  const trimmedCandidate = candidate.trim()
  const sameAsPrimary = trimmedCandidate !== '' && trimmedCandidate === primaryModel.trim()
  const candidateSuggestions = discoveredModels.filter(
    m => m.name.trim() !== '' && m.name.trim() !== primaryModel.trim(),
  )
  const canEvaluate =
    enabled &&
    !isDirty &&
    trimmedCandidate !== '' &&
    !sameAsPrimary &&
    !!config?.eval_case_count &&
    config.revision != null

  const handleEvaluateAlternate = () => {
    if (!canEvaluate || !config) return
    setFeedback(null)
    operations.prepare([config], trimmedCandidate)
  }

  const handleDeleteAlternate = (modelName: string) => {
    if (!config || isDirty) return
    void operations.perform(async () => {
      setDeletingModel(modelName)
      setFeedback(null)
      try {
        await deleteLLMModelEval('tool_agent', modelName, config.revision)
      } catch (err) {
        setFeedback(assessmentWriteError(err, t))
      } finally {
        setDeletingModel(null)
      }
    })
  }

  return (
    <div className="pt-2 border-t border-neutral-100 dark:border-neutral-800/60">
      <button
        type="button"
        onClick={() => setOpen(v => !v)}
        aria-expanded={open}
        className="w-full flex items-center justify-between py-1 text-left text-xs font-medium text-neutral-700 dark:text-neutral-300 hover:text-neutral-900 dark:hover:text-neutral-100 cursor-pointer transition-colors"
      >
        <span className="flex items-center gap-2">
          <span>{t('llmSettings.alternateModels.title')}</span>
          {approvedCount > 0 && (
            <span className="px-1.5 py-0.5 rounded bg-green-100 dark:bg-green-900/40 text-green-700 dark:text-green-300 font-mono text-[11px]">
              {approvedCount}
            </span>
          )}
        </span>
        <span className="text-neutral-400">{open ? '−' : '+'}</span>
      </button>

      {open && (
        <div className="mt-2 space-y-3">
          <p className="text-xs text-neutral-500 dark:text-neutral-400">
            {t('llmSettings.alternateModels.description')}
          </p>

          {entries.length === 0 ? (
            <p className="text-xs text-neutral-400 dark:text-neutral-500 italic">
              {t('llmSettings.alternateModels.empty')}
            </p>
          ) : (
            <ul className="space-y-1.5">
              {entries.map(entry => (
                <li
                  key={entry.modelName}
                  className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-2 rounded-lg border border-neutral-200 dark:border-neutral-700 px-3 py-1.5 text-xs"
                >
                  <div className="flex items-center gap-2 min-w-0">
                    <span className="font-mono text-neutral-800 dark:text-neutral-200 truncate">{entry.modelName}</span>
                    <span
                      className={`px-1.5 py-0.5 rounded text-[11px] whitespace-nowrap ${
                        entry.state === 'approved'
                          ? 'bg-green-100 dark:bg-green-900/40 text-green-700 dark:text-green-300'
                          : entry.state === 'failed'
                            ? 'bg-rose-100 dark:bg-rose-900/40 text-rose-700 dark:text-rose-300'
                            : 'bg-amber-100 dark:bg-amber-900/40 text-amber-700 dark:text-amber-300'
                      }`}
                    >
                      {entry.state === 'approved'
                        ? t('llmSettings.alternateModels.statusApproved')
                        : entry.state === 'failed'
                          ? t('llmSettings.alternateModels.statusFailed')
                          : t('llmSettings.alternateModels.statusStale')}
                    </span>
                  </div>
                  <button
                    type="button"
                    onClick={() => handleDeleteAlternate(entry.modelName)}
                    disabled={isDirty || deletingModel === entry.modelName || config?.revision == null}
                    className="cursor-pointer text-xs text-neutral-500 hover:text-rose-600 dark:hover:text-rose-400 disabled:opacity-40 whitespace-nowrap"
                  >
                    {t('llmSettings.alternateModels.remove')}
                  </button>
                  {entry.effortOmitted && (
                    <p className="col-span-2 text-neutral-600 dark:text-neutral-400">{t('llmSettings.run.omitted')}</p>
                  )}
                </li>
              ))}
            </ul>
          )}

          <div className="flex flex-wrap gap-2">
            <label htmlFor={inputID} className="sr-only">
              {t('llmSettings.alternateModels.inputLabel')}
            </label>
            <input
              id={inputID}
              type="text"
              list={candidateSuggestions.length > 0 ? datalistID : undefined}
              maxLength={200}
              value={candidate}
              onChange={e => setCandidate(e.target.value)}
              placeholder={t('llmSettings.alternateModels.inputPlaceholder')}
              className="flex-1 min-w-[12rem] rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-1.5 text-sm text-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
            />
            {candidateSuggestions.length > 0 && (
              <datalist id={datalistID}>
                {candidateSuggestions.map(m => (
                  <option key={m.name} value={m.name} />
                ))}
              </datalist>
            )}
            <button
              type="button"
              onClick={handleEvaluateAlternate}
              disabled={!canEvaluate}
              className="cursor-pointer px-3 py-1.5 text-xs font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-40 disabled:cursor-not-allowed transition-colors"
            >
              {t('llmSettings.alternateModels.evalButton')}
            </button>
          </div>

          {isDirty && (
            <p className="text-xs text-amber-600 dark:text-amber-400">{t('llmSettings.alternateModels.saveFirst')}</p>
          )}
          {sameAsPrimary && (
            <p className="text-xs text-amber-600 dark:text-amber-400">
              {t('llmSettings.alternateModels.sameAsPrimary')}
            </p>
          )}
          {feedback && (
            <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">
              {feedback}
            </p>
          )}
        </div>
      )}
    </div>
  )
}

function LLMConfigCard({
  roles,
  shared,
  hasDraft,
  operations,
  draft,
  feedback,
  onEdit,
  onSave,
}: {
  roles: LLMSystemConfig[]
  shared: boolean
  hasDraft: boolean
  operations: LLMOperations
  draft: Draft
  feedback: Record<string, SaveFeedback>
  onEdit: (draft: Draft | null) => void
  onSave: (draft: Draft) => void
}) {
  const { t } = useTranslation()
  const { presetId, backend, apiBase, modelName, contextWindow, effort, apiKey, apiKeyState, enabledByRole } = draft
  const primaryConfig = roles.find(role => role.enabled) ?? roles[0]
  const roleNames = roles.map(role => role.role)
  const [testResult, setTestResult] = useState<LLMTestResult | null>(null)
  const [localSaveError, setLocalSaveError] = useState<string | null>(null)
  const [waiverReasons, setWaiverReasons] = useState<Record<string, { text: string; revision: string }>>({})
  const [waivingRole, setWaivingRole] = useState<string | null>(null)
  const [discoveredModels, setDiscoveredModels] = useState<LLMModelInfo[]>([])
  const [useModelDropdown, setUseModelDropdown] = useState(false)
  const [modelLoadError, setModelLoadError] = useState<string | null>(null)
  const [isLoadingModels, setIsLoadingModels] = useState(false)
  const [isTesting, setIsTesting] = useState(false)
  const contextWindowInputID = useId()
  const conflicts = roles.some(role => {
    const outcome = feedback[role.role]
    return (
      (outcome && !outcome.saved && outcome.conflict) ||
      draft.base.find(old => old.role === role.role)?.revision !== role.revision
    )
  })
  const failed = roles.some(role => feedback[role.role]?.saved === false)
  const isDirty = conflicts || failed || !matchesSaved(draft, roles)
  function edit(changes: Partial<Draft>) {
    const next = { ...draft, ...changes }
    if (next.backend !== backend || next.apiBase !== apiBase) {
      next.apiKey = ''
      next.apiKeyState = 'unchanged'
      setDiscoveredModels([])
      setUseModelDropdown(false)
    }
    setModelLoadError(null)
    setLocalSaveError(null)
    setTestResult(null)
    const reverted = !failed && !conflicts && matchesSaved(next, roles) && next.presetId === fromSaved(roles).presetId
    onEdit(reverted ? null : next)
  }

  const preset = getPreset(presetId)
  const roleConfigsByName = new Map(roles.map(role => [role.role, role]))
  const needsURL = backend !== 'disabled'
  const needsAPIKey = preset.requiresApiKey
  const activeRoleNames = roleNames.filter(roleName => enabledByRole[roleName])
  const anyStoredKey = roles.some(role => role.has_api_key)
  const matchingStoredKeyRole = findMatchingStoredKeyRole(roles, backend, apiBase, '')
  const hasMatchingStoredKey = matchingStoredKeyRole !== ''
  const sharedProviderBaseChanged = activeRoleNames.some(roleName => {
    const cfg = roleConfigsByName.get(roleName)
    return !!cfg?.has_api_key && (backend !== cfg.backend_type || apiBase !== (cfg.api_base || ''))
  })
  const validateBeforeSave = (): string | null => {
    if (activeRoleNames.length === 0) return null
    if (backend === 'disabled') return t('llmSettings.validation.backendRequired')
    if (needsURL && !apiBase.trim()) return t('llmSettings.validation.apiBaseRequired')
    if (!modelName.trim()) return t('llmSettings.validation.modelRequired')
    const contextWindowError = validateContextWindowInput(contextWindow, t)
    if (contextWindowError) return contextWindowError
    if (sharedProviderBaseChanged && apiKeyState === 'unchanged') {
      return t('llmSettings.validation.keyResetRequired')
    }
    if (needsAPIKey && apiKeyState !== 'set') {
      const roleWithoutKey = activeRoleNames.find(roleName => !roleConfigsByName.get(roleName)?.has_api_key)
      if (roleWithoutKey || apiKeyState === 'clear')
        return t(shared ? 'llmSettings.validation.sharedCloudKeyRequired' : 'llmSettings.validation.cloudKeyRequired')
    }
    return null
  }

  const handlePresetChange = (nextPresetId: ProviderPresetId) => {
    const nextPreset = getPreset(nextPresetId)
    edit({
      presetId: nextPresetId,
      backend: nextPreset.backendType,
      effort: nextPreset.backendType === backend ? effort : null,
      apiBase: !apiBase.trim() || KNOWN_DEFAULT_URLS.has(apiBase.trim()) ? nextPreset.defaultUrl : apiBase,
      contextWindow: contextWindowAfterPresetChange(contextWindow, nextPreset) ?? contextWindow,
      apiKey: '',
      apiKeyState: 'unchanged',
    })
  }

  const loadModels = async () => {
    const trimmedBase = apiBase.trim()
    if (!trimmedBase || backend === 'disabled') return
    setIsLoadingModels(true)
    setModelLoadError(null)
    try {
      const roleForKey =
        apiKeyState === 'clear' ? undefined : findMatchingStoredKeyRole(roles, backend, trimmedBase, primaryConfig.role)
      const models = await fetchLLMModels({
        role: roleForKey,
        backend_type: backend,
        api_base: trimmedBase,
        api_key: apiKey || undefined,
      })
      setDiscoveredModels(models)
      if (models.length > 0) {
        setUseModelDropdown(true)
      } else {
        setModelLoadError(t('llmSettings.models.empty'))
      }
    } catch (err) {
      setModelLoadError(mutationErrorMessage(err, t))
    } finally {
      setIsLoadingModels(false)
    }
  }

  const runTest = async () => {
    const contextWindowError = validateContextWindowInput(contextWindow, t)
    if (contextWindowError) {
      setTestResult({ success: false, message: contextWindowError })
      return
    }
    const trimmedBase = apiBase.trim()
    if (!trimmedBase) {
      setTestResult({ success: false, message: t('llmSettings.validation.apiBaseRequired') })
      return
    }
    setIsTesting(true)
    setTestResult(null)
    try {
      const roleForKey =
        apiKeyState === 'clear' ? undefined : findMatchingStoredKeyRole(roles, backend, trimmedBase, primaryConfig.role)
      const result = await testLLMConnection({
        role: roleForKey,
        backend_type: backend,
        api_base: trimmedBase,
        model_name: modelName,
        api_key: apiKey || undefined,
      })
      setTestResult(result)
    } catch (err) {
      setTestResult({ success: false, message: mutationErrorMessage(err, t) })
    }
    setIsTesting(false)
  }

  const saveWaiver = (roleName: string) => {
    const draftReason = waiverReasons[roleName]
    const reason = draftReason?.text.trim()
    if (isDirty || !reason) return
    void operations.perform(async () => {
      setWaivingRole(roleName)
      setLocalSaveError(null)
      try {
        await waiveLLMEval(roleName, reason, draftReason.revision)
        setWaiverReasons(current => {
          const next = { ...current }
          delete next[roleName]
          return next
        })
      } catch (err) {
        setLocalSaveError(assessmentWriteError(err, t))
      } finally {
        setWaivingRole(null)
      }
    })
  }

  const handleSave = () => {
    const validationError = validateBeforeSave()
    setLocalSaveError(validationError)
    if (!validationError && !conflicts) onSave(draft)
  }

  const activeRoles = roles.filter(role => role.enabled)
  const unavailable = activeRoles.some(role => !role.eval_case_count || role.revision == null)
  const evalDisabledReason = isDirty
    ? t('llmSettings.eval.saveBeforeEvalSentence')
    : unavailable
      ? t('llmSettings.run.unavailable')
      : null
  const waiverDisabledReason = isDirty ? t('llmSettings.eval.saveBeforeWaiver') : null
  return (
    <div className="space-y-4">
      {shared && (
        <div>
          <h3 className="font-medium text-neutral-900 dark:text-neutral-100">{t('llmSettings.shared.title')}</h3>
          <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">{t('llmSettings.shared.description')}</p>
        </div>
      )}
      <div className={shared ? 'grid gap-3 md:grid-cols-2' : ''}>
        {roles.map(role => {
          const failedCases = failedCasesFromReport(role.eval_report)
          const outcome = feedback[role.role]
          const reason = waiverReasons[role.role]
          return (
            <div
              key={role.role}
              className={
                shared
                  ? 'rounded-lg border border-neutral-100 dark:border-neutral-800 px-3 py-2 space-y-2'
                  : 'space-y-2'
              }
            >
              <div className="flex items-start justify-between gap-3">
                <div className="min-w-0 wrap-anywhere">
                  <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
                    {getRoleLabel(role.role, t)}
                  </h3>
                  <p className="text-xs text-neutral-500 dark:text-neutral-400">{getRoleDescription(role.role, t)}</p>
                  <span
                    className={`mt-1 inline-block rounded px-2 py-0.5 text-xs ${
                      role.eval_status === 'passed'
                        ? 'bg-green-100 text-green-700 dark:bg-green-900/30 dark:text-green-300'
                        : role.eval_status === 'waived'
                          ? 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-300'
                          : role.eval_status === 'failed'
                            ? 'bg-rose-100 text-rose-700 dark:bg-rose-900/30 dark:text-rose-300'
                            : 'bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300'
                    }`}
                  >
                    {t('llmSettings.statusWithValue', { status: evalStatusLabel(role.eval_status, t) })}
                  </span>
                  {outcome &&
                    (!outcome.saved ? (
                      <p role="alert" className="text-xs text-rose-600">
                        {t('llmSettings.saveFailed', { error: outcome.error })}
                      </p>
                    ) : outcome.warning ? (
                      <p role="status" className="text-xs text-amber-700 dark:text-amber-300">
                        {t('llmSettings.saveWarning', { warning: outcome.warning })}
                      </p>
                    ) : (
                      <p className="text-xs text-green-700 dark:text-green-300">{t('llmSettings.run.saved')}</p>
                    ))}
                  {role.eval_report?.reasoning_effort_omitted === true && (
                    <p className="text-xs">{t('llmSettings.run.omitted')}</p>
                  )}
                  {failedCases.length > 0 && (role.eval_status === 'failed' || role.eval_status === 'waived') && (
                    <p className="mt-1 text-xs text-rose-600 dark:text-rose-400">
                      {t('llmSettings.eval.failedCasesList', { cases: failedCases.join(', ') })}
                    </p>
                  )}
                </div>
                <Toggle
                  checked={!!enabledByRole[role.role]}
                  onChange={checked => {
                    const defaultPreset = getPreset('llama_server')
                    edit({
                      enabledByRole: { ...enabledByRole, [role.role]: checked },
                      ...(checked && backend === 'disabled'
                        ? {
                            presetId: defaultPreset.id,
                            backend: defaultPreset.backendType,
                            apiBase: apiBase || defaultPreset.defaultUrl,
                          }
                        : {}),
                    })
                  }}
                  aria-label={t('llmSettings.enableRole', { role: getRoleLabel(role.role, t) })}
                />
              </div>
              {enabledByRole[role.role] && role.eval_status === 'failed' && (
                <div className="flex gap-2">
                  <input
                    type="text"
                    value={reason?.text ?? ''}
                    onChange={e =>
                      setWaiverReasons(current => ({
                        ...current,
                        [role.role]: { text: e.target.value, revision: reason?.text ? reason.revision : role.revision },
                      }))
                    }
                    placeholder={t('llmSettings.waiver.reasonPlaceholder')}
                    className="min-w-0 flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-2 py-1 text-xs text-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
                    aria-label={
                      shared
                        ? t('llmSettings.waiver.reasonAriaLabel', { role: getRoleLabel(role.role, t) })
                        : t('llmSettings.waiver.reasonLabel')
                    }
                  />
                  <button
                    type="button"
                    onClick={() => saveWaiver(role.role)}
                    disabled={
                      !!waiverDisabledReason ||
                      waivingRole === role.role ||
                      !reason?.text.trim() ||
                      role.revision == null ||
                      reason.revision !== role.revision
                    }
                    title={waiverDisabledReason ?? undefined}
                    className="cursor-pointer px-2 py-1 rounded-lg text-xs border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors whitespace-nowrap"
                  >
                    {waivingRole === role.role ? t('common.saving') : t('llmSettings.waiver.submit')}
                  </button>
                </div>
              )}
              {reason?.text && reason.revision !== role.revision && (
                <p className="text-xs text-amber-700 dark:text-amber-300">
                  {t('llmSettings.run.config_changed')}{' '}
                  <button
                    type="button"
                    className="text-accent-DEFAULT hover:underline cursor-pointer"
                    onClick={() =>
                      setWaiverReasons(current => ({ ...current, [role.role]: { text: '', revision: role.revision } }))
                    }
                  >
                    {t('common.cancel')}
                  </button>
                </p>
              )}
              {enabledByRole[role.role] && role.eval_status === 'failed' && waiverDisabledReason && (
                <p className="text-xs text-amber-600 dark:text-amber-400">{waiverDisabledReason}</p>
              )}
            </div>
          )
        })}
      </div>

      {activeRoleNames.length > 0 && (
        <div className="space-y-3">
          <div>
            <label className="text-xs font-medium text-neutral-600 dark:text-neutral-400 uppercase tracking-wide">
              {t('llmSettings.fields.provider')}
            </label>
            <select
              value={presetId}
              onChange={e => handlePresetChange(e.target.value as ProviderPresetId)}
              aria-label={t('llmSettings.fields.provider')}
              className="mt-1 w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm text-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
            >
              {PROVIDER_PRESETS.map(item => (
                <option key={item.id} value={item.id}>
                  {t(item.labelKey)}
                </option>
              ))}
            </select>
            {preset.freeTierPrivacyHint && (
              <p className="mt-1.5 text-xs text-amber-700 dark:text-amber-300 bg-amber-50 dark:bg-amber-950/30 border border-amber-200 dark:border-amber-900/50 rounded-lg px-3 py-2">
                {t('llmSettings.privacy.freeTierHint')}
              </p>
            )}
          </div>

          {needsURL && (
            <div>
              <label className="text-xs font-medium text-neutral-600 dark:text-neutral-400 uppercase tracking-wide">
                {t('llmSettings.fields.apiBaseUrl')}
              </label>
              <input
                type="text"
                value={apiBase}
                aria-label={t('llmSettings.fields.apiBaseUrl')}
                onChange={e => edit({ apiBase: e.target.value })}
                placeholder={preset.defaultUrl || 'https://...'}
                className="mt-1 w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono text-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
              />
            </div>
          )}

          {needsURL && (
            <div>
              <div className="flex items-center justify-between">
                <label className="text-xs font-medium text-neutral-600 dark:text-neutral-400 uppercase tracking-wide">
                  {t('llmSettings.fields.model')}
                </label>
                {discoveredModels.length > 0 && (
                  <button
                    type="button"
                    onClick={() => setUseModelDropdown(v => !v)}
                    className="cursor-pointer text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300"
                  >
                    {useModelDropdown ? t('llmSettings.models.manualInput') : t('llmSettings.models.chooseFromList')}
                  </button>
                )}
              </div>
              <div className="flex flex-wrap gap-2 mt-1">
                {useModelDropdown && discoveredModels.length > 0 ? (
                  <select
                    value={modelName}
                    aria-label={t('llmSettings.fields.model')}
                    onChange={e => edit({ modelName: e.target.value })}
                    className="min-w-0 flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm text-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
                  >
                    <option value="">{t('llmSettings.fields.selectModel')}</option>
                    {modelName && !discoveredModels.some(m => m.name === modelName) && (
                      <option value={modelName}>{modelName}</option>
                    )}
                    {discoveredModels.map(m => (
                      <option key={m.name} value={m.name}>
                        {m.display_name ? `${m.display_name} (${m.name})` : m.name}
                      </option>
                    ))}
                  </select>
                ) : (
                  <input
                    type="text"
                    value={modelName}
                    aria-label={t('llmSettings.fields.model')}
                    onChange={e => edit({ modelName: e.target.value })}
                    placeholder={preset.modelPlaceholder}
                    className="min-w-0 flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono text-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
                  />
                )}
                <button
                  type="button"
                  onClick={loadModels}
                  disabled={isLoadingModels || !apiBase.trim()}
                  className="cursor-pointer px-3 py-2 rounded-lg text-sm border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors whitespace-nowrap"
                >
                  {isLoadingModels ? t('common.loading') : t('llmSettings.actions.loadModels')}
                </button>
              </div>
              {modelLoadError && <p className="mt-1 text-xs text-rose-600 dark:text-rose-400">{modelLoadError}</p>}
            </div>
          )}

          {needsURL && (
            <div>
              <label
                htmlFor={contextWindowInputID}
                className="text-xs font-medium text-neutral-600 dark:text-neutral-400 uppercase tracking-wide"
              >
                {t('llmSettings.fields.contextWindow')}
              </label>
              <input
                id={contextWindowInputID}
                type="number"
                min={CONTEXT_WINDOW_MIN}
                max={CONTEXT_WINDOW_MAX}
                step={1024}
                value={contextWindow}
                onChange={e => edit({ contextWindow: e.target.value })}
                placeholder={t('llmSettings.fields.contextWindowPlaceholder')}
                className="mt-1 w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono text-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
              />
              <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
                {t('llmSettings.fields.contextWindowHint')}
              </p>
            </div>
          )}

          {needsURL && backend !== 'anthropic' && (
            <label className="block text-xs font-medium text-neutral-600 dark:text-neutral-400">
              {t('llmSettings.run.effort')}
              <select
                value={effort ?? ''}
                onChange={event => edit({ effort: (event.target.value || null) as ReasoningEffort })}
                className="mt-1 w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm text-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
              >
                <option value="">{t('llmSettings.run.default')}</option>
                {['low', 'medium', 'high'].map(level => (
                  <option key={level} value={level}>
                    {t(`llmSettings.run.${level}`)}
                  </option>
                ))}
              </select>
            </label>
          )}
          {needsURL && (
            <div>
              <label className="text-xs font-medium text-neutral-600 dark:text-neutral-400 uppercase tracking-wide">
                {t('llmSettings.fields.apiKey')}{' '}
                {!needsAPIKey && (
                  <span className="normal-case font-normal text-neutral-400">({t('llmSettings.apiKey.optional')})</span>
                )}{' '}
                {hasMatchingStoredKey && apiKeyState === 'unchanged' && (
                  <span className="text-green-500">{t('llmSettings.apiKey.set')}</span>
                )}
                {apiKeyState === 'clear' && (
                  <span className="text-amber-500">{t('llmSettings.apiKey.willDelete')}</span>
                )}
              </label>
              <div className="mt-1 flex gap-2">
                <input
                  type="password"
                  autoComplete="new-password"
                  value={apiKey}
                  aria-label={t('llmSettings.fields.apiKey')}
                  onChange={e => edit({ apiKey: e.target.value, apiKeyState: e.target.value ? 'set' : 'unchanged' })}
                  placeholder={
                    anyStoredKey
                      ? t(shared ? 'llmSettings.apiKey.sharedPlaceholder' : 'llmSettings.apiKey.placeholder')
                      : 'sk-...'
                  }
                  className="min-w-0 flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono text-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
                />
                {anyStoredKey && (
                  <button
                    type="button"
                    onClick={() => {
                      edit({ apiKey: '', apiKeyState: apiKeyState === 'clear' ? 'unchanged' : 'clear' })
                    }}
                    className="cursor-pointer px-3 py-2 rounded-lg text-sm border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors whitespace-nowrap"
                  >
                    {apiKeyState === 'clear' ? t('llmSettings.apiKey.keep') : t('common.delete')}
                  </button>
                )}
              </div>
            </div>
          )}

          <div className="flex flex-wrap items-center gap-3 pt-1">
            <button
              type="button"
              onClick={runTest}
              disabled={isTesting || !needsURL || !apiBase.trim()}
              className="cursor-pointer px-3 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
            >
              {isTesting ? t('llmSettings.actions.testing') : t('llmSettings.actions.testConnection')}
            </button>
            <button
              type="button"
              onClick={() => operations.prepare(activeRoles)}
              disabled={unavailable || !needsURL || !modelName || isDirty || !activeRoles.length}
              title={evalDisabledReason ?? undefined}
              className="cursor-pointer px-3 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
            >
              {t('llmSettings.actions.startEval')}
            </button>
            {testResult && (
              <span className={`text-xs ${testResult.success ? 'text-green-500' : 'text-rose-500'}`}>
                {testResult.success ? 'OK' : t('common.error')} {llmTestMessage(testResult, t)}
                {testResult.latency_ms ? ` (${testResult.latency_ms}ms)` : ''}
              </span>
            )}
            {testResult && llmTestWarning(testResult, t) && (
              <p className="text-xs text-amber-600 dark:text-amber-400 mt-1">! {llmTestWarning(testResult, t)}</p>
            )}
          </div>
          {evalDisabledReason && <p className="text-xs text-amber-600 dark:text-amber-400">{evalDisabledReason}</p>}

          {enabledByRole['tool_agent'] && roleConfigsByName.get('tool_agent') && (
            <ToolAgentAlternateModelsSection
              config={roleConfigsByName.get('tool_agent')}
              primaryModel={modelName}
              discoveredModels={discoveredModels}
              enabled={Boolean(enabledByRole['tool_agent'])}
              isDirty={isDirty}
              operations={operations}
            />
          )}
        </div>
      )}

      {conflicts && (
        <p role="alert" className="text-sm text-amber-700 dark:text-amber-300">
          {t('llmSettings.run.config_changed')}
        </p>
      )}
      <div className="flex flex-wrap gap-3 justify-end pt-1">
        {hasDraft && (
          <button
            type="button"
            className="cursor-pointer text-sm text-accent-DEFAULT hover:underline"
            onClick={() => {
              setDiscoveredModels([])
              setTestResult(null)
              setLocalSaveError(null)
              onEdit(null)
            }}
          >
            {t('llmSettings.run.discard')}
          </button>
        )}
        <button
          type="button"
          onClick={handleSave}
          disabled={conflicts}
          className="cursor-pointer px-4 py-1.5 text-sm rounded-lg text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
        >
          {t('common.save')}
        </button>
      </div>
      {localSaveError && (
        <p role="alert" className="text-sm text-red-600 dark:text-red-400">
          {t('llmSettings.saveFailed', { error: localSaveError })}
        </p>
      )}
    </div>
  )
}
