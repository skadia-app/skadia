import { useId, useState, useEffect } from 'react'
import Toggle from '@/components/Toggle'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import {
  fetchLLMConfig,
  saveLLMRole,
  fetchLLMModels,
  testLLMConnection,
  runLLMEval,
  deleteLLMModelEval,
  waiveLLMEval,
  type LLMBackendType,
  type LLMModelInfo,
  type LLMSystemConfig,
  type LLMTestResult,
  type LLMAPIKeyState,
  type LLMSaveResult,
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

function failedCasesFromReport(report?: Record<string, unknown>): string[] {
  const raw = report?.failed_cases
  if (!Array.isArray(raw)) return []
  return raw.filter((item): item is string => typeof item === 'string' && item.trim().length > 0)
}

function isSuccessfulEvalMessage(message: string, t: TFunction): boolean {
  return (
    message === t('llmSettings.eval.allActivePassed') ||
    message === t('llmSettings.eval.allPassed') ||
    message === t('llmSettings.eval.passed')
  )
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

function mutationErrorMessage(err: unknown, t: TFunction): string {
  if (err && typeof err === 'object') {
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

export default function LLMSettingsPage() {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const [separateRolesOverride, setSeparateRolesOverride] = useState<boolean | null>(null)
  const { data: configs = [], isLoading } = useQuery({
    queryKey: ['llm-config'],
    queryFn: fetchLLMConfig,
  })

  if (isLoading) {
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('common.loading')}</div>
  }

  const roles = configs.filter(isManagedRole).sort((a, b) => {
    const ai = ROLE_ORDER.indexOf(a.role)
    const bi = ROLE_ORDER.indexOf(b.role)
    if (ai !== -1 || bi !== -1) {
      return (ai === -1 ? Number.MAX_SAFE_INTEGER : ai) - (bi === -1 ? Number.MAX_SAFE_INTEGER : bi)
    }
    return a.role.localeCompare(b.role)
  })
  const primaryRole = roles.find(config => config.role === 'tool_agent') ?? roles[0]
  const hasActiveSeparateConfig = roles.some(
    config => config.role !== primaryRole?.role && config.enabled && !sameConnection(config, primaryRole),
  )
  const separateRoles = separateRolesOverride ?? hasActiveSeparateConfig
  const sharedRoleNames = roles.map(config => config.role)

  const handleConfigChange = () => {
    qc.invalidateQueries({ queryKey: ['llm-config'] })
    qc.invalidateQueries({ queryKey: ['user-llm-options'] })
    qc.invalidateQueries({ queryKey: ['ml-user-settings', 'chat-profile-defaults'] })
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
            checked={!separateRoles}
            onChange={checked => setSeparateRolesOverride(!checked)}
            aria-label={t('llmSettings.sharedToggle.ariaLabel')}
          />
        </div>
      </section>

      <div className="space-y-4">
        {!separateRoles && primaryRole ? (
          <LLMSharedConfigCard
            roles={roles}
            primaryConfig={primaryRole}
            roleNames={sharedRoleNames}
            onSave={handleConfigChange}
          />
        ) : (
          roles.map(config => {
            const role = config.role
            return <LLMRoleCard key={role} role={role} config={config} onSave={handleConfigChange} />
          })
        )}
      </div>
      <LLMWriteTrustLimit />
      <OcrPromptsSection />
    </div>
  )
}

interface AlternateModelEntry {
  modelName: string
  state: 'approved' | 'failed' | 'stale'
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
  for (const item of rawList) {
    const identity =
      item && typeof item.identity === 'object' && item.identity !== null
        ? (item.identity as Record<string, unknown>)
        : undefined
    const rawName =
      (typeof item?.model_name === 'string' && item.model_name.trim()) ||
      (typeof identity?.model_name === 'string' && identity.model_name.trim()) ||
      ''
    if (!rawName || rawName === savedPrimary || approvedSet.has(rawName)) {
      continue
    }
    const status = typeof item?.status === 'string' ? item.status : ''
    // Later entries in model_evals supersede earlier ones for the same model name.
    byName.set(rawName, {
      modelName: rawName,
      state: status === 'failed' ? 'failed' : 'stale',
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
  onChanged,
}: {
  config: LLMSystemConfig | undefined
  primaryModel: string
  discoveredModels: LLMModelInfo[]
  enabled: boolean
  isDirty: boolean
  onChanged: () => void
}) {
  const { t } = useTranslation()
  const inputID = useId()
  const datalistID = useId()
  const [open, setOpen] = useState(false)
  const [candidate, setCandidate] = useState('')
  const [isRunning, setIsRunning] = useState(false)
  const [deletingModel, setDeletingModel] = useState<string | null>(null)
  const [feedback, setFeedback] = useState<{ ok: boolean; message: string } | null>(null)

  const entries = collectAlternateModelEntries(config)
  const approvedCount = entries.filter(e => e.state === 'approved').length
  const trimmedCandidate = candidate.trim()
  const sameAsPrimary = trimmedCandidate !== '' && trimmedCandidate === primaryModel.trim()
  const candidateSuggestions = discoveredModels.filter(
    m => m.name.trim() !== '' && m.name.trim() !== primaryModel.trim(),
  )
  const canEvaluate = enabled && !isDirty && trimmedCandidate !== '' && !sameAsPrimary && !isRunning

  const handleEvaluateAlternate = async () => {
    if (!canEvaluate) return
    setIsRunning(true)
    setFeedback(null)
    try {
      const res = await runLLMEval('tool_agent', trimmedCandidate)
      if (res.error) {
        setFeedback({ ok: false, message: res.error })
      } else if (res.status === 'passed') {
        setFeedback({
          ok: true,
          message: t('llmSettings.alternateModels.evalPassed', { model: trimmedCandidate }),
        })
        setCandidate('')
      } else {
        const failed = res.failed_cases?.join(', ')
        setFeedback({
          ok: false,
          message: failed
            ? t('llmSettings.alternateModels.evalFailedWithCases', { model: trimmedCandidate, cases: failed })
            : t('llmSettings.alternateModels.evalFailed', { model: trimmedCandidate }),
        })
      }
      onChanged()
    } catch (err) {
      setFeedback({ ok: false, message: mutationErrorMessage(err, t) })
    } finally {
      setIsRunning(false)
    }
  }

  const handleDeleteAlternate = async (modelName: string) => {
    setDeletingModel(modelName)
    setFeedback(null)
    try {
      await deleteLLMModelEval('tool_agent', modelName)
      onChanged()
    } catch (err) {
      setFeedback({ ok: false, message: mutationErrorMessage(err, t) })
    } finally {
      setDeletingModel(null)
    }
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
                  className="flex items-center justify-between gap-2 rounded-lg border border-neutral-200 dark:border-neutral-700 px-3 py-1.5 text-xs"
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
                    disabled={deletingModel === entry.modelName}
                    className="cursor-pointer text-xs text-neutral-500 hover:text-rose-600 dark:hover:text-rose-400 disabled:opacity-40 whitespace-nowrap"
                  >
                    {t('llmSettings.alternateModels.remove')}
                  </button>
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
              value={candidate}
              onChange={e => setCandidate(e.target.value)}
              placeholder={t('llmSettings.alternateModels.inputPlaceholder')}
              className="flex-1 min-w-[12rem] rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-1.5 text-sm text-neutral-900 dark:text-neutral-100 focus:outline-none"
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
              className="cursor-pointer px-3 py-1.5 text-xs font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-40 disabled:cursor-not-allowed transition-colors whitespace-nowrap"
            >
              {isRunning ? t('llmSettings.actions.evaluating') : t('llmSettings.alternateModels.evalButton')}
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
            <p className={`text-xs ${feedback.ok ? 'text-green-600 dark:text-green-400' : 'text-rose-500'}`}>
              {feedback.message}
            </p>
          )}
        </div>
      )}
    </div>
  )
}

function LLMSharedConfigCard({
  roles,
  primaryConfig,
  roleNames,
  onSave,
}: {
  roles: LLMSystemConfig[]
  primaryConfig: LLMSystemConfig
  roleNames: string[]
  onSave: () => void
}) {
  const { t } = useTranslation()
  const [presetId, setPresetId] = useState<ProviderPresetId>(() =>
    detectPreset(primaryConfig.backend_type, primaryConfig.api_base),
  )
  const [backend, setBackend] = useState<LLMBackendType>(primaryConfig.backend_type || 'disabled')
  const [apiBase, setApiBase] = useState(primaryConfig.api_base || '')
  const [modelName, setModelName] = useState(primaryConfig.model_name || '')
  const [contextWindow, setContextWindow] = useState(contextWindowToInput(primaryConfig.context_window))
  const [apiKey, setApiKey] = useState('')
  const [apiKeyState, setApiKeyState] = useState<LLMAPIKeyState>('unchanged')
  const [enabledByRole, setEnabledByRole] = useState<Record<string, boolean>>({})
  const [testResult, setTestResult] = useState<LLMTestResult | null>(null)
  const [evalResult, setEvalResult] = useState<string | null>(null)
  const [localSaveError, setLocalSaveError] = useState<string | null>(null)
  const [saveWarning, setSaveWarning] = useState<string | null>(null)
  const [waiverReasons, setWaiverReasons] = useState<Record<string, string>>({})
  const [waivingRole, setWaivingRole] = useState<string | null>(null)
  const [discoveredModels, setDiscoveredModels] = useState<LLMModelInfo[]>([])
  const [useModelDropdown, setUseModelDropdown] = useState(false)
  const [modelLoadError, setModelLoadError] = useState<string | null>(null)
  const [isLoadingModels, setIsLoadingModels] = useState(false)
  const [isTesting, setIsTesting] = useState(false)
  const [isEvaluating, setIsEvaluating] = useState(false)
  const contextWindowInputID = useId()

  useEffect(() => {
    setPresetId(detectPreset(primaryConfig.backend_type, primaryConfig.api_base))
    setBackend(primaryConfig.backend_type || 'disabled')
    setApiBase(primaryConfig.api_base || '')
    setModelName(primaryConfig.model_name || '')
    setContextWindow(contextWindowToInput(primaryConfig.context_window))
    setApiKey('')
    setApiKeyState('unchanged')
    setEnabledByRole(Object.fromEntries(roles.map(role => [role.role, role.enabled])))
    setTestResult(null)
    setEvalResult(null)
    setLocalSaveError(null)
    setSaveWarning(null)
    setWaiverReasons({})
    setWaivingRole(null)
    setDiscoveredModels([])
    setUseModelDropdown(false)
    setModelLoadError(null)
  }, [primaryConfig, roles])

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
    return !!cfg?.has_api_key && (backend !== cfg.backend_type || (apiBase || '') !== (cfg.api_base || ''))
  })
  const isDirty =
    backend !== (primaryConfig.backend_type || 'disabled') ||
    (apiBase || '') !== (primaryConfig.api_base || '') ||
    (modelName || '') !== (primaryConfig.model_name || '') ||
    contextWindow !== contextWindowToInput(primaryConfig.context_window) ||
    apiKeyState !== 'unchanged' ||
    roles.some(role => enabledByRole[role.role] !== role.enabled)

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
      if (roleWithoutKey) return t('llmSettings.validation.sharedCloudKeyRequired')
    }
    return null
  }

  const saveMutation = useMutation({
    mutationFn: async () => {
      const results = await Promise.all(
        roleNames.map(roleName =>
          saveLLMRole(roleName, {
            backend_type: backend,
            api_base: apiBase || undefined,
            model_name: modelName || undefined,
            context_window: parseContextWindowInput(contextWindow),
            api_key: apiKeyState === 'set' ? apiKey : undefined,
            api_key_state: apiKeyState,
            enabled: !!enabledByRole[roleName],
          }),
        ),
      )
      return results.find(result => result?.warning) ?? results[0]
    },
    onMutate: () => {
      setLocalSaveError(null)
      setSaveWarning(null)
    },
    onSuccess: result => {
      setSaveWarning(result?.warning ?? null)
      onSave()
    },
    onError: err => {
      setLocalSaveError(mutationErrorMessage(err, t))
    },
  })

  const handlePresetChange = (nextPresetId: ProviderPresetId) => {
    const nextPreset = getPreset(nextPresetId)
    setPresetId(nextPresetId)
    setBackend(nextPreset.backendType)
    const trimmedCurrent = apiBase.trim()
    if (!trimmedCurrent || KNOWN_DEFAULT_URLS.has(trimmedCurrent)) {
      setApiBase(nextPreset.defaultUrl)
    }
    const nextContextWindow = contextWindowAfterPresetChange(contextWindow, nextPreset)
    if (nextContextWindow !== null) setContextWindow(nextContextWindow)
    setDiscoveredModels([])
    setUseModelDropdown(false)
    setModelLoadError(null)
    setTestResult(null)
    setEvalResult(null)
    setLocalSaveError(null)
    setSaveWarning(null)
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

  const runEval = async () => {
    if (isDirty) {
      setEvalResult(t('llmSettings.eval.saveBeforeEval'))
      return
    }
    setIsEvaluating(true)
    setEvalResult(null)
    try {
      const results = await Promise.all(
        activeRoleNames.map(async roleName => ({ roleName, result: await runLLMEval(roleName) })),
      )
      const failed = results.filter(item => item.result.status !== 'passed')
      setEvalResult(
        failed.length === 0
          ? t('llmSettings.eval.allActivePassed')
          : t('llmSettings.eval.failedSummary', {
              summary: failed
                .map(item =>
                  item.result.error
                    ? `${getRoleLabel(item.roleName, t)} ${evalStatusLabel(item.result.status, t)} (${item.result.error})`
                    : `${getRoleLabel(item.roleName, t)} ${evalStatusLabel(item.result.status, t)}`,
                )
                .join(', '),
            }),
      )
      onSave()
    } catch (err) {
      setEvalResult(t('llmSettings.eval.failed', { error: mutationErrorMessage(err, t) }))
    }
    setIsEvaluating(false)
  }

  const saveWaiver = async (roleName: string) => {
    if (isDirty) {
      setLocalSaveError(t('llmSettings.eval.saveBeforeWaiver'))
      return
    }
    const reason = (waiverReasons[roleName] ?? '').trim()
    if (!reason) return
    setWaivingRole(roleName)
    setEvalResult(null)
    setLocalSaveError(null)
    try {
      await waiveLLMEval(roleName, reason)
      setWaiverReasons(current => {
        const next = { ...current }
        delete next[roleName]
        return next
      })
      onSave()
    } catch (err) {
      setLocalSaveError(mutationErrorMessage(err, t))
    } finally {
      setWaivingRole(null)
    }
  }

  const handleSave = () => {
    const validationError = validateBeforeSave()
    if (validationError) {
      setLocalSaveError(validationError)
      return
    }
    saveMutation.mutate()
  }

  const saveError = localSaveError ?? (saveMutation.isError ? mutationErrorMessage(saveMutation.error, t) : null)
  const evalDisabledReason = isDirty ? t('llmSettings.eval.saveBeforeEvalSentence') : null
  const waiverDisabledReason = isDirty ? t('llmSettings.eval.saveBeforeWaiver') : null

  return (
    <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-5 space-y-4">
      <div>
        <h3 className="font-medium text-neutral-900 dark:text-neutral-100">{t('llmSettings.shared.title')}</h3>
        <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">{t('llmSettings.shared.description')}</p>
      </div>

      <div className="grid gap-3 md:grid-cols-2">
        {roles.map(role => {
          const failedCases = failedCasesFromReport(role.eval_report)
          return (
            <div
              key={role.role}
              className="rounded-lg border border-neutral-100 dark:border-neutral-800 px-3 py-2 space-y-2"
            >
              <div className="flex items-start justify-between gap-3">
                <div>
                  <div className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
                    {getRoleLabel(role.role, t)}
                  </div>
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
                  {failedCases.length > 0 && (role.eval_status === 'failed' || role.eval_status === 'waived') && (
                    <p className="mt-1 text-xs text-rose-600 dark:text-rose-400">
                      {t('llmSettings.eval.failedCasesList', { cases: failedCases.join(', ') })}
                    </p>
                  )}
                </div>
                <Toggle
                  checked={!!enabledByRole[role.role]}
                  onChange={checked => {
                    setEnabledByRole(current => ({ ...current, [role.role]: checked }))
                    setEvalResult(null)
                    setLocalSaveError(null)
                    setSaveWarning(null)
                    if (checked && backend === 'disabled') {
                      const defaultPreset = getPreset('llama_server')
                      setPresetId(defaultPreset.id)
                      setBackend(defaultPreset.backendType)
                      if (!apiBase) setApiBase(defaultPreset.defaultUrl)
                    }
                  }}
                  aria-label={t('llmSettings.enableRole', { role: getRoleLabel(role.role, t) })}
                />
              </div>
              {enabledByRole[role.role] && role.eval_status === 'failed' && (
                <div className="flex gap-2">
                  <input
                    type="text"
                    value={waiverReasons[role.role] ?? ''}
                    onChange={e => setWaiverReasons(current => ({ ...current, [role.role]: e.target.value }))}
                    placeholder={t('llmSettings.waiver.reasonPlaceholder')}
                    className="min-w-0 flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-2 py-1 text-xs text-neutral-900 dark:text-neutral-100 focus:outline-none"
                    aria-label={t('llmSettings.waiver.reasonAriaLabel', { role: getRoleLabel(role.role, t) })}
                  />
                  <button
                    type="button"
                    onClick={() => saveWaiver(role.role)}
                    disabled={
                      !!waiverDisabledReason || waivingRole === role.role || !(waiverReasons[role.role] ?? '').trim()
                    }
                    title={waiverDisabledReason ?? undefined}
                    className="cursor-pointer px-2 py-1 rounded-lg text-xs border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors whitespace-nowrap"
                  >
                    {waivingRole === role.role ? t('common.saving') : t('llmSettings.waiver.submit')}
                  </button>
                </div>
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
              className="mt-1 w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm text-neutral-900 dark:text-neutral-100 focus:outline-none"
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
                onChange={e => {
                  setApiBase(e.target.value)
                  setTestResult(null)
                  setEvalResult(null)
                  setModelLoadError(null)
                  setLocalSaveError(null)
                  setSaveWarning(null)
                }}
                placeholder={preset.defaultUrl || 'https://...'}
                className="mt-1 w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono text-neutral-900 dark:text-neutral-100 focus:outline-none"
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
              <div className="flex gap-2 mt-1">
                {useModelDropdown && discoveredModels.length > 0 ? (
                  <select
                    value={modelName}
                    onChange={e => {
                      setModelName(e.target.value)
                      setTestResult(null)
                      setEvalResult(null)
                      setLocalSaveError(null)
                      setSaveWarning(null)
                    }}
                    className="flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm text-neutral-900 dark:text-neutral-100 focus:outline-none"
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
                    onChange={e => {
                      setModelName(e.target.value)
                      setTestResult(null)
                      setEvalResult(null)
                      setLocalSaveError(null)
                      setSaveWarning(null)
                    }}
                    placeholder={preset.modelPlaceholder}
                    className="flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono text-neutral-900 dark:text-neutral-100 focus:outline-none"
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
                onChange={e => {
                  setContextWindow(e.target.value)
                  setEvalResult(null)
                  setLocalSaveError(null)
                  setSaveWarning(null)
                }}
                placeholder={t('llmSettings.fields.contextWindowPlaceholder')}
                className="mt-1 w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono text-neutral-900 dark:text-neutral-100 focus:outline-none"
              />
              <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
                {t('llmSettings.fields.contextWindowHint')}
              </p>
            </div>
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
                  onChange={e => {
                    setApiKey(e.target.value)
                    setApiKeyState(e.target.value ? 'set' : 'unchanged')
                    setTestResult(null)
                    setEvalResult(null)
                    setModelLoadError(null)
                    setLocalSaveError(null)
                    setSaveWarning(null)
                  }}
                  placeholder={anyStoredKey ? t('llmSettings.apiKey.sharedPlaceholder') : 'sk-...'}
                  className="flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono text-neutral-900 dark:text-neutral-100 focus:outline-none"
                />
                {anyStoredKey && (
                  <button
                    type="button"
                    onClick={() => {
                      setApiKey('')
                      setApiKeyState(apiKeyState === 'clear' ? 'unchanged' : 'clear')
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
              onClick={runEval}
              disabled={isEvaluating || !needsURL || !modelName || isDirty || activeRoleNames.length === 0}
              title={evalDisabledReason ?? undefined}
              className="cursor-pointer px-3 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
            >
              {isEvaluating ? t('llmSettings.actions.evaluating') : t('llmSettings.actions.startEval')}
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
            {evalResult && (
              <span
                className={`text-xs ${isSuccessfulEvalMessage(evalResult, t) ? 'text-green-500' : 'text-rose-500'}`}
              >
                {evalResult}
              </span>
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
              onChanged={onSave}
            />
          )}
        </div>
      )}

      <div className="flex justify-end pt-1">
        <button
          type="button"
          onClick={handleSave}
          disabled={saveMutation.isPending}
          className="cursor-pointer px-4 py-1.5 text-sm rounded-lg text-white bg-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
        >
          {saveMutation.isPending ? t('common.saving') : t('common.save')}
        </button>
      </div>
      {saveError && (
        <p role="alert" className="text-sm text-red-600 dark:text-red-400">
          {t('llmSettings.saveFailed', { error: saveError })}
        </p>
      )}
      {saveWarning && (
        <p role="status" className="text-sm text-amber-600 dark:text-amber-400">
          {t('llmSettings.saveWarning', { warning: saveWarning })}
        </p>
      )}
    </div>
  )
}

function LLMRoleCard({
  role,
  roleLabel,
  roleDescription,
  config,
  allRoleConfigs,
  saveRoleNames,
  onSave,
}: {
  role: string
  roleLabel?: string
  roleDescription?: string
  config?: LLMSystemConfig
  allRoleConfigs?: LLMSystemConfig[]
  saveRoleNames?: string[]
  onSave: () => void
}) {
  const { t } = useTranslation()
  const [presetId, setPresetId] = useState<ProviderPresetId>(() => detectPreset(config?.backend_type, config?.api_base))
  const [backend, setBackend] = useState<LLMBackendType>(config?.backend_type || 'disabled')
  const [apiBase, setApiBase] = useState(config?.api_base || '')
  const [modelName, setModelName] = useState(config?.model_name || '')
  const [contextWindow, setContextWindow] = useState(contextWindowToInput(config?.context_window))
  const [apiKey, setApiKey] = useState('')
  const [apiKeyState, setApiKeyState] = useState<LLMAPIKeyState>('unchanged')
  const [enabled, setEnabled] = useState(config?.enabled || false)
  const [testResult, setTestResult] = useState<LLMTestResult | null>(null)
  const [evalResult, setEvalResult] = useState<string | null>(null)
  const [waiverReason, setWaiverReason] = useState('')
  const [isWaiving, setIsWaiving] = useState(false)
  const [localSaveError, setLocalSaveError] = useState<string | null>(null)
  const [saveWarning, setSaveWarning] = useState<string | null>(null)
  const [discoveredModels, setDiscoveredModels] = useState<LLMModelInfo[]>([])
  const [useModelDropdown, setUseModelDropdown] = useState(false)
  const [modelLoadError, setModelLoadError] = useState<string | null>(null)
  const [isLoadingModels, setIsLoadingModels] = useState(false)
  const [isTesting, setIsTesting] = useState(false)
  const [isEvaluating, setIsEvaluating] = useState(false)
  const contextWindowInputID = useId()

  const rolesToSave = saveRoleNames?.length ? saveRoleNames : [role]
  const isSharedCard = rolesToSave.length > 1
  const roleConfigsByName = new Map((allRoleConfigs ?? (config ? [config] : [])).map(item => [item.role, item]))

  useEffect(() => {
    setPresetId(detectPreset(config?.backend_type, config?.api_base))
    setBackend(config?.backend_type || 'disabled')
    setApiBase(config?.api_base || '')
    setModelName(config?.model_name || '')
    setContextWindow(contextWindowToInput(config?.context_window))
    setApiKey('')
    setApiKeyState('unchanged')
    setEnabled(config?.enabled || false)
    setLocalSaveError(null)
    setSaveWarning(null)
    setDiscoveredModels([])
    setUseModelDropdown(false)
    setModelLoadError(null)
  }, [config])

  const preset = getPreset(presetId)

  const saveMutation = useMutation({
    mutationFn: async () => {
      const update = {
        backend_type: backend,
        api_base: apiBase || undefined,
        model_name: modelName || undefined,
        context_window: parseContextWindowInput(contextWindow),
        api_key: apiKeyState === 'set' ? apiKey : undefined,
        api_key_state: apiKeyState,
        enabled,
      }
      const results = await Promise.all(rolesToSave.map(roleName => saveLLMRole(roleName, update)))
      return results.find(result => result?.warning) ?? results[0]
    },
    onMutate: () => {
      setLocalSaveError(null)
      setSaveWarning(null)
    },
    onSuccess: (result?: LLMSaveResult) => {
      setLocalSaveError(null)
      setSaveWarning(result?.warning ?? null)
      onSave()
    },
    onError: err => {
      setLocalSaveError(mutationErrorMessage(err, t))
    },
  })

  const handlePresetChange = (nextPresetId: ProviderPresetId) => {
    const nextPreset = getPreset(nextPresetId)
    setPresetId(nextPresetId)
    setBackend(nextPreset.backendType)
    const trimmedCurrent = apiBase.trim()
    if (!trimmedCurrent || KNOWN_DEFAULT_URLS.has(trimmedCurrent)) {
      setApiBase(nextPreset.defaultUrl)
    }
    const nextContextWindow = contextWindowAfterPresetChange(contextWindow, nextPreset)
    if (nextContextWindow !== null) setContextWindow(nextContextWindow)
    setDiscoveredModels([])
    setUseModelDropdown(false)
    setModelLoadError(null)
    setTestResult(null)
    setEvalResult(null)
    setLocalSaveError(null)
    setSaveWarning(null)
  }

  const loadModels = async () => {
    const trimmedBase = apiBase.trim()
    if (!trimmedBase || backend === 'disabled') return
    setIsLoadingModels(true)
    setModelLoadError(null)
    try {
      const models = await fetchLLMModels({
        role: apiKeyState === 'clear' ? undefined : role,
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
      const result = await testLLMConnection({
        role: apiKeyState === 'clear' ? undefined : role,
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

  const runEval = async () => {
    if (isDirty) {
      setEvalResult(t('llmSettings.eval.saveBeforeEval'))
      return
    }
    setIsEvaluating(true)
    setEvalResult(null)
    try {
      const results = await Promise.all(
        rolesToSave.map(async roleName => ({ roleName, result: await runLLMEval(roleName) })),
      )
      const failed = results.filter(item => item.result.status !== 'passed')
      if (failed.length === 0) {
        setEvalResult(isSharedCard ? t('llmSettings.eval.allPassed') : t('llmSettings.eval.passed'))
      } else {
        setEvalResult(
          t('llmSettings.eval.failedSummary', {
            summary: failed
              .map(item =>
                item.result.error
                  ? `${getRoleLabel(item.roleName, t)} ${evalStatusLabel(item.result.status, t)} (${item.result.error})`
                  : `${getRoleLabel(item.roleName, t)} ${evalStatusLabel(item.result.status, t)}`,
              )
              .join(', '),
          }),
        )
      }
      onSave()
    } catch (err) {
      setEvalResult(t('llmSettings.eval.failed', { error: mutationErrorMessage(err, t) }))
    }
    setIsEvaluating(false)
  }

  const saveWaiver = async () => {
    if (isDirty) {
      setLocalSaveError(t('llmSettings.eval.saveBeforeWaiver'))
      return
    }
    const reason = waiverReason.trim()
    if (!reason) return
    setIsWaiving(true)
    setEvalResult(null)
    try {
      await waiveLLMEval(role, reason)
      setWaiverReason('')
      setEvalResult(t('llmSettings.waiver.saved'))
      onSave()
    } catch (err) {
      setLocalSaveError(mutationErrorMessage(err, t))
    }
    setIsWaiving(false)
  }

  const needsURL = backend !== 'disabled'
  const needsAPIKey = preset.requiresApiKey
  const providerBaseChanged =
    !!config?.has_api_key && (backend !== config.backend_type || (apiBase || '') !== (config.api_base || ''))
  const isDirty =
    backend !== (config?.backend_type || 'disabled') ||
    (apiBase || '') !== (config?.api_base || '') ||
    (modelName || '') !== (config?.model_name || '') ||
    contextWindow !== contextWindowToInput(config?.context_window) ||
    enabled !== (config?.enabled || false) ||
    apiKeyState !== 'unchanged'
  const saveError = localSaveError ?? (saveMutation.isError ? mutationErrorMessage(saveMutation.error, t) : null)
  const evalDisabledReason = isDirty ? t('llmSettings.eval.saveBeforeEvalSentence') : null
  const waiverDisabledReason = isDirty ? t('llmSettings.eval.saveBeforeWaiver') : null
  const failedCases = failedCasesFromReport(config?.eval_report)

  const validateBeforeSave = (): string | null => {
    if (!enabled) return null
    if (backend === 'disabled') return t('llmSettings.validation.backendRequired')
    if (needsURL && !apiBase.trim()) return t('llmSettings.validation.apiBaseRequired')
    if (!modelName.trim()) return t('llmSettings.validation.modelRequired')
    const contextWindowError = validateContextWindowInput(contextWindow, t)
    if (contextWindowError) return contextWindowError
    if (needsAPIKey && !config?.has_api_key && apiKeyState !== 'set')
      return t('llmSettings.validation.cloudKeyRequired')
    if (isSharedCard && needsAPIKey && apiKeyState !== 'set') {
      const roleWithoutKey = rolesToSave.find(roleName => !roleConfigsByName.get(roleName)?.has_api_key)
      if (roleWithoutKey) return t('llmSettings.validation.sharedCloudKeyRequired')
    }
    if (providerBaseChanged && apiKeyState === 'unchanged') return t('llmSettings.validation.keyResetRequired')
    return null
  }

  const handleEnabledChange = (nextEnabled: boolean) => {
    setEnabled(nextEnabled)
    setTestResult(null)
    setEvalResult(null)
    setLocalSaveError(null)
    setSaveWarning(null)
    if (nextEnabled && backend === 'disabled') {
      const defaultPreset = getPreset('llama_server')
      setPresetId(defaultPreset.id)
      setBackend(defaultPreset.backendType)
      if (!apiBase) setApiBase(defaultPreset.defaultUrl)
    }
  }

  const handleApiBaseChange = (nextApiBase: string) => {
    setApiBase(nextApiBase)
    setTestResult(null)
    setEvalResult(null)
    setModelLoadError(null)
    setLocalSaveError(null)
    setSaveWarning(null)
  }

  const handleModelNameChange = (nextModelName: string) => {
    setModelName(nextModelName)
    setTestResult(null)
    setEvalResult(null)
    setLocalSaveError(null)
    setSaveWarning(null)
  }

  const handleContextWindowChange = (nextContextWindow: string) => {
    setContextWindow(nextContextWindow)
    setEvalResult(null)
    setLocalSaveError(null)
    setSaveWarning(null)
  }

  const handleSave = () => {
    const validationError = validateBeforeSave()
    if (validationError) {
      setLocalSaveError(validationError)
      return
    }
    saveMutation.mutate()
  }

  return (
    <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-5 space-y-4">
      <div className="flex items-start justify-between">
        <div>
          <h3 className="font-medium text-neutral-900 dark:text-neutral-100">{roleLabel ?? getRoleLabel(role, t)}</h3>
          <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
            {roleDescription ?? getRoleDescription(role, t)}
          </p>
          {isSharedCard ? (
            <div className="flex flex-wrap items-center gap-2 mt-2 text-xs">
              {rolesToSave.map(roleName => {
                const roleConfig = roleConfigsByName.get(roleName)
                return (
                  <span
                    key={roleName}
                    className="rounded bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300 px-2 py-0.5"
                  >
                    {getRoleLabel(roleName, t)}: {evalStatusLabel(roleConfig?.eval_status, t)}
                  </span>
                )
              })}
            </div>
          ) : (
            config && (
              <div className="flex flex-wrap items-center gap-2 mt-2 text-xs">
                <span
                  className={`rounded px-2 py-0.5 ${
                    config.eval_status === 'passed'
                      ? 'bg-green-100 text-green-700 dark:bg-green-900/30 dark:text-green-300'
                      : config.eval_status === 'waived'
                        ? 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-300'
                        : config.eval_status === 'failed'
                          ? 'bg-rose-100 text-rose-700 dark:bg-rose-900/30 dark:text-rose-300'
                          : 'bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300'
                  }`}
                >
                  {t('llmSettings.statusWithValue', { status: evalStatusLabel(config.eval_status, t) })}
                </span>
                {config.eval_status === 'waived' && (
                  <span className="text-amber-600 dark:text-amber-400">{t('llmSettings.waiver.active')}</span>
                )}
                {failedCases.length > 0 && (config.eval_status === 'failed' || config.eval_status === 'waived') && (
                  <span className="text-rose-600 dark:text-rose-400">
                    {t('llmSettings.eval.failedCasesList', { cases: failedCases.join(', ') })}
                  </span>
                )}
              </div>
            )
          )}
        </div>
        <Toggle
          checked={enabled}
          onChange={handleEnabledChange}
          aria-label={t('llmSettings.enableRole', { role: roleLabel ?? getRoleLabel(role, t) })}
        />
      </div>

      {enabled && (
        <div className="space-y-3">
          {/* Provider preset selector */}
          <div>
            <label className="text-xs font-medium text-neutral-600 dark:text-neutral-400 uppercase tracking-wide">
              {t('llmSettings.fields.provider')}
            </label>
            <select
              value={presetId}
              onChange={e => handlePresetChange(e.target.value as ProviderPresetId)}
              aria-label={t('llmSettings.fields.provider')}
              className="mt-1 w-full rounded-lg border border-neutral-200 dark:border-neutral-700
                         bg-white dark:bg-neutral-800 px-3 py-2 text-sm
                         text-neutral-900 dark:text-neutral-100 focus:outline-none"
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

          {/* API base URL */}
          {needsURL && (
            <div>
              <label className="text-xs font-medium text-neutral-600 dark:text-neutral-400 uppercase tracking-wide">
                {t('llmSettings.fields.apiBaseUrl')}
              </label>
              <input
                type="text"
                value={apiBase}
                onChange={e => handleApiBaseChange(e.target.value)}
                placeholder={preset.defaultUrl || 'https://...'}
                className="mt-1 w-full rounded-lg border border-neutral-200 dark:border-neutral-700
                           bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono
                           text-neutral-900 dark:text-neutral-100 focus:outline-none"
              />
            </div>
          )}

          {/* Model selector */}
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
              <div className="flex gap-2 mt-1">
                {useModelDropdown && discoveredModels.length > 0 ? (
                  <select
                    value={modelName}
                    onChange={e => handleModelNameChange(e.target.value)}
                    className="flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700
                               bg-white dark:bg-neutral-800 px-3 py-2 text-sm
                               text-neutral-900 dark:text-neutral-100 focus:outline-none"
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
                    onChange={e => handleModelNameChange(e.target.value)}
                    placeholder={preset.modelPlaceholder}
                    className="flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700
                               bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono
                               text-neutral-900 dark:text-neutral-100 focus:outline-none"
                  />
                )}
                <button
                  type="button"
                  onClick={loadModels}
                  disabled={isLoadingModels || !apiBase.trim()}
                  className="cursor-pointer px-3 py-2 rounded-lg text-sm border border-neutral-200 dark:border-neutral-700
                             text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800
                             disabled:opacity-50 disabled:cursor-not-allowed transition-colors whitespace-nowrap"
                >
                  {isLoadingModels ? t('common.loading') : t('llmSettings.actions.loadModels')}
                </button>
              </div>
              {modelLoadError && <p className="mt-1 text-xs text-rose-600 dark:text-rose-400">{modelLoadError}</p>}
            </div>
          )}

          {/* Context window */}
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
                onChange={e => handleContextWindowChange(e.target.value)}
                placeholder={t('llmSettings.fields.contextWindowPlaceholder')}
                className="mt-1 w-full rounded-lg border border-neutral-200 dark:border-neutral-700
                           bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono
                           text-neutral-900 dark:text-neutral-100 focus:outline-none"
              />
              <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
                {t('llmSettings.fields.contextWindowHint')}
              </p>
            </div>
          )}

          {/* API key (available for all active providers, optional for local/custom) */}
          {needsURL && (
            <div>
              <label className="text-xs font-medium text-neutral-600 dark:text-neutral-400 uppercase tracking-wide">
                {t('llmSettings.fields.apiKey')}{' '}
                {!needsAPIKey && (
                  <span className="normal-case font-normal text-neutral-400">({t('llmSettings.apiKey.optional')})</span>
                )}{' '}
                {config?.has_api_key && apiKeyState === 'unchanged' && (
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
                  onChange={e => {
                    setApiKey(e.target.value)
                    setApiKeyState(e.target.value ? 'set' : 'unchanged')
                    setTestResult(null)
                    setEvalResult(null)
                    setModelLoadError(null)
                    setLocalSaveError(null)
                    setSaveWarning(null)
                  }}
                  placeholder={config?.has_api_key ? t('llmSettings.apiKey.placeholder') : 'sk-...'}
                  className="flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700
                             bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono
                             text-neutral-900 dark:text-neutral-100 focus:outline-none"
                />
                {config?.has_api_key && (
                  <button
                    type="button"
                    onClick={() => {
                      setApiKey('')
                      setApiKeyState(apiKeyState === 'clear' ? 'unchanged' : 'clear')
                      setTestResult(null)
                      setEvalResult(null)
                      setLocalSaveError(null)
                      setSaveWarning(null)
                    }}
                    className="cursor-pointer px-3 py-2 rounded-lg text-sm border border-neutral-200 dark:border-neutral-700
                               text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800
                               transition-colors whitespace-nowrap"
                  >
                    {apiKeyState === 'clear' ? t('llmSettings.apiKey.keep') : t('common.delete')}
                  </button>
                )}
              </div>
              {providerBaseChanged && apiKeyState === 'unchanged' && (
                <p className="mt-1 text-xs text-amber-600 dark:text-amber-400">
                  {t('llmSettings.validation.keyResetRequired')}
                </p>
              )}
            </div>
          )}

          {/* Connection checks */}
          <div className="flex flex-wrap items-center gap-3 pt-1">
            <button
              type="button"
              onClick={runTest}
              disabled={isTesting || !needsURL || !apiBase.trim()}
              className="cursor-pointer px-3 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700
                         text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800
                         disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
            >
              {isTesting ? t('llmSettings.actions.testing') : t('llmSettings.actions.testConnection')}
            </button>
            <button
              type="button"
              onClick={runEval}
              disabled={isEvaluating || !needsURL || !modelName || isDirty}
              title={evalDisabledReason ?? undefined}
              className="cursor-pointer px-3 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700
                         text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800
                         disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
            >
              {isEvaluating ? t('llmSettings.actions.evaluating') : t('llmSettings.actions.startEval')}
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
            {evalResult && (
              <span
                className={`text-xs ${isSuccessfulEvalMessage(evalResult, t) ? 'text-green-500' : 'text-rose-500'}`}
              >
                {evalResult}
              </span>
            )}
          </div>
          {evalDisabledReason && <p className="text-xs text-amber-600 dark:text-amber-400">{evalDisabledReason}</p>}

          {!isSharedCard && config?.eval_status === 'failed' && (
            <div className="pt-2 space-y-2">
              <label
                htmlFor={`waiver-${role}`}
                className="text-xs font-medium text-neutral-600 dark:text-neutral-400 uppercase tracking-wide"
              >
                {t('llmSettings.waiver.reasonLabel')}
              </label>
              <div className="flex gap-2">
                <input
                  id={`waiver-${role}`}
                  type="text"
                  value={waiverReason}
                  onChange={e => setWaiverReason(e.target.value)}
                  placeholder={t('llmSettings.waiver.reasonPlaceholderLong')}
                  className="flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700
                             bg-white dark:bg-neutral-800 px-3 py-2 text-sm
                             text-neutral-900 dark:text-neutral-100 focus:outline-none"
                />
                <button
                  type="button"
                  onClick={saveWaiver}
                  disabled={!!waiverDisabledReason || isWaiving || !waiverReason.trim()}
                  title={waiverDisabledReason ?? undefined}
                  className="cursor-pointer px-3 py-2 rounded-lg text-sm border border-neutral-200 dark:border-neutral-700
                             text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800
                             disabled:opacity-50 disabled:cursor-not-allowed transition-colors whitespace-nowrap"
                >
                  {isWaiving ? t('common.saving') : t('llmSettings.waiver.submit')}
                </button>
              </div>
              {waiverDisabledReason && (
                <p className="text-xs text-amber-600 dark:text-amber-400">{waiverDisabledReason}</p>
              )}
            </div>
          )}
          {!isSharedCard && role === 'tool_agent' && (
            <ToolAgentAlternateModelsSection
              config={config}
              primaryModel={modelName}
              discoveredModels={discoveredModels}
              enabled={enabled}
              isDirty={isDirty}
              onChanged={onSave}
            />
          )}
        </div>
      )}

      {/* Save button stays visible even when disabled */}
      <div className="flex justify-end pt-1">
        <button
          type="button"
          onClick={handleSave}
          disabled={saveMutation.isPending}
          className="cursor-pointer px-4 py-1.5 text-sm rounded-lg text-white bg-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
        >
          {saveMutation.isPending ? t('common.saving') : t('common.save')}
        </button>
      </div>
      {saveError && (
        <p role="alert" className="text-sm text-red-600 dark:text-red-400">
          {t('llmSettings.saveFailed', { error: saveError })}
        </p>
      )}
      {saveWarning && (
        <p role="status" className="text-sm text-amber-600 dark:text-amber-400">
          {t('llmSettings.saveWarning', { warning: saveWarning })}
        </p>
      )}
    </div>
  )
}
