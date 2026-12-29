import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import {
  fetchLLMModels,
  testLLMConnection,
  type LLMModelInfo,
  type LLMSystemConfig,
  type LLMTestResult,
} from '@/api/llmSettings'
import {
  type Draft,
  type ProviderPresetId,
  KNOWN_DEFAULT_URLS,
  getPreset,
  contextWindowAfterPresetChange,
  validateContextWindowInput,
  fromSaved,
  matchesSaved,
  findMatchingStoredKeyRole,
} from './llmConfigForm'
import { mutationErrorMessage, type SaveFeedback } from './llmFeedback'

export interface LLMConfigFormOptions {
  roles: LLMSystemConfig[]
  shared: boolean
  draft: Draft
  feedback: Record<string, SaveFeedback>
  onEdit: (draft: Draft | null) => void
  onSave: (draft: Draft) => void
}

export function useLLMConfigForm({ roles, shared, draft, feedback, onEdit, onSave }: LLMConfigFormOptions) {
  const { t } = useTranslation()
  const { presetId, backend, apiBase, modelName, contextWindow, effort, apiKey, apiKeyState, enabledByRole } = draft
  const primaryConfig = roles.find(role => role.enabled) ?? roles[0]
  const roleNames = roles.map(role => role.role)
  const [testResult, setTestResult] = useState<LLMTestResult | null>(null)
  const [localSaveError, setLocalSaveError] = useState<string | null>(null)
  const [discoveredModels, setDiscoveredModels] = useState<LLMModelInfo[]>([])
  const [useModelDropdown, setUseModelDropdown] = useState(false)
  const [modelLoadError, setModelLoadError] = useState<string | null>(null)
  const [isLoadingModels, setIsLoadingModels] = useState(false)
  const [isTesting, setIsTesting] = useState(false)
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

  const handleSave = () => {
    const validationError = validateBeforeSave()
    setLocalSaveError(validationError)
    if (!validationError && !conflicts) onSave(draft)
  }

  function toggleRole(role: string, checked: boolean) {
    const defaultPreset = getPreset('llama_server')
    edit({
      enabledByRole: { ...enabledByRole, [role]: checked },
      ...(checked && backend === 'disabled'
        ? {
            presetId: defaultPreset.id,
            backend: defaultPreset.backendType,
            apiBase: apiBase || defaultPreset.defaultUrl,
          }
        : {}),
    })
  }

  function discard() {
    setDiscoveredModels([])
    setTestResult(null)
    setLocalSaveError(null)
    onEdit(null)
  }

  return {
    edit,
    handlePresetChange,
    handleSave,
    discard,
    toggleRole,
    isDirty,
    conflicts,
    localSaveError,
    setLocalSaveError,
    preset,
    needsURL,
    needsAPIKey,
    anyStoredKey,
    hasMatchingStoredKey,
    hasActiveRoles: activeRoleNames.length > 0,
    toolAgentConfig: roleConfigsByName.get('tool_agent'),
    modelDiscovery: {
      discoveredModels,
      useModelDropdown,
      onToggleModelDropdown: () => setUseModelDropdown(v => !v),
      onLoadModels: loadModels,
      isLoadingModels,
      modelLoadError,
    },
    connectionTest: { isTesting, testResult, runTest },
  }
}
