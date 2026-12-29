import { useTranslation } from 'react-i18next'
import type { LLMOperations } from '../LLMEvaluation'
import { type ProviderPresetId, PROVIDER_PRESETS } from './llmConfigForm'
import { llmTestMessage, llmTestWarning } from './llmFeedback'
import { useLLMConfigForm, type LLMConfigFormOptions } from './useLLMConfigForm'
import LLMRoleControls from './LLMRoleControls'
import LLMModelFields from './LLMModelFields'
import ToolAgentAlternateModelsSection from './ToolAgentAlternateModelsSection'

export default function LLMConfigCard({
  roles,
  shared,
  hasDraft,
  operations,
  draft,
  feedback,
  onEdit,
  onSave,
}: LLMConfigFormOptions & {
  hasDraft: boolean
  operations: LLMOperations
}) {
  const { t } = useTranslation()
  const { presetId, backend, apiBase, modelName, contextWindow, effort, apiKey, apiKeyState, enabledByRole } = draft
  const {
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
    hasActiveRoles,
    toolAgentConfig,
    modelDiscovery,
    connectionTest: { isTesting, testResult, runTest },
  } = useLLMConfigForm({ roles, shared, draft, feedback, onEdit, onSave })
  const activeRoles = roles.filter(role => role.enabled)
  const unavailable = activeRoles.some(role => !role.eval_case_count || role.revision == null)
  const evalDisabledReason = isDirty
    ? t('llmSettings.eval.saveBeforeEvalSentence')
    : unavailable
      ? t('llmSettings.run.unavailable')
      : null
  return (
    <div className="space-y-4">
      {shared && (
        <div>
          <h3 className="font-medium text-neutral-900 dark:text-neutral-100">{t('llmSettings.shared.title')}</h3>
          <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">{t('llmSettings.shared.description')}</p>
        </div>
      )}
      <LLMRoleControls
        roles={roles}
        shared={shared}
        enabledByRole={enabledByRole}
        feedback={feedback}
        operations={operations}
        isDirty={isDirty}
        setLocalSaveError={setLocalSaveError}
        onToggleRole={toggleRole}
      />

      {hasActiveRoles && (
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
            <LLMModelFields
              values={{ modelName, contextWindow, effort }}
              onChange={edit}
              showReasoningEffort={backend !== 'anthropic'}
              modelPlaceholder={preset.modelPlaceholder}
              {...modelDiscovery}
              canLoadModels={!!apiBase.trim()}
            />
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

          {enabledByRole['tool_agent'] && toolAgentConfig && (
            <ToolAgentAlternateModelsSection
              config={toolAgentConfig}
              primaryModel={modelName}
              discoveredModels={modelDiscovery.discoveredModels}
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
            onClick={discard}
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
