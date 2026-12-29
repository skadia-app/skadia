import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import type { LLMModelInfo, ReasoningEffort } from '@/api/llmSettings'

export const CONTEXT_WINDOW_MIN = 1024
export const CONTEXT_WINDOW_MAX = 2000000

export interface LLMModelValues {
  modelName: string
  contextWindow: string
  effort: ReasoningEffort
}

interface LLMModelFieldsProps {
  values: LLMModelValues
  onChange: (changes: Partial<LLMModelValues>) => void
  contextWindowInputID: string
  showReasoningEffort: boolean
  modelPlaceholder: string
  discoveredModels: LLMModelInfo[]
  useModelDropdown: boolean
  onToggleModelDropdown: () => void
  onLoadModels: () => void
  isLoadingModels: boolean
  canLoadModels: boolean
  modelLoadError: string | null
}

export default function LLMModelFields({
  values: { modelName, contextWindow, effort },
  onChange,
  contextWindowInputID,
  showReasoningEffort,
  modelPlaceholder,
  discoveredModels,
  useModelDropdown,
  onToggleModelDropdown,
  onLoadModels,
  isLoadingModels,
  canLoadModels,
  modelLoadError,
}: LLMModelFieldsProps) {
  const { t } = useTranslation()
  const modelInputID = useId()
  return (
    <>
      <div>
        <div className="flex items-center justify-between">
          <label
            htmlFor={modelInputID}
            className="text-xs font-medium text-neutral-600 dark:text-neutral-400 uppercase tracking-wide"
          >
            {t('llmSettings.fields.model')}
          </label>
          {discoveredModels.length > 0 && (
            <button
              type="button"
              onClick={onToggleModelDropdown}
              className="cursor-pointer text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300"
            >
              {useModelDropdown ? t('llmSettings.models.manualInput') : t('llmSettings.models.chooseFromList')}
            </button>
          )}
        </div>
        <div className="flex flex-wrap gap-2 mt-1">
          {useModelDropdown && discoveredModels.length > 0 ? (
            <select
              id={modelInputID}
              value={modelName}
              aria-label={t('llmSettings.fields.model')}
              onChange={e => onChange({ modelName: e.target.value })}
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
              id={modelInputID}
              type="text"
              value={modelName}
              aria-label={t('llmSettings.fields.model')}
              onChange={e => onChange({ modelName: e.target.value })}
              placeholder={modelPlaceholder}
              className="min-w-0 flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono text-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
            />
          )}
          <button
            type="button"
            onClick={onLoadModels}
            disabled={isLoadingModels || !canLoadModels}
            className="cursor-pointer px-3 py-2 rounded-lg text-sm border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors whitespace-nowrap"
          >
            {isLoadingModels ? t('common.loading') : t('llmSettings.actions.loadModels')}
          </button>
        </div>
        {modelLoadError && <p className="mt-1 text-xs text-rose-600 dark:text-rose-400">{modelLoadError}</p>}
      </div>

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
          onChange={e => onChange({ contextWindow: e.target.value })}
          placeholder={t('llmSettings.fields.contextWindowPlaceholder')}
          className="mt-1 w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm font-mono text-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
        />
        <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
          {t('llmSettings.fields.contextWindowHint')}
        </p>
      </div>

      {showReasoningEffort && (
        <label className="block text-xs font-medium text-neutral-600 dark:text-neutral-400">
          {t('llmSettings.run.effort')}
          <select
            value={effort ?? ''}
            onChange={event => onChange({ effort: (event.target.value || null) as ReasoningEffort })}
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
    </>
  )
}
