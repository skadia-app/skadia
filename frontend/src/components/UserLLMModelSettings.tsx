import { useId, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchUserLLMOptions, saveUserLLMConfig, type UserLLMRoleOption } from '@/api/llmSettings'
import { useToast } from '@/lib/toast'

export default function UserLLMModelSettings() {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const { addToast } = useToast()
  const selectID = useId()

  const {
    data: options,
    isLoading,
    isError,
  } = useQuery({
    queryKey: ['user-llm-options'],
    queryFn: fetchUserLLMOptions,
  })

  const [draftModel, setDraftModel] = useState<string | null>(null)

  const saveMutation = useMutation({
    mutationFn: ({ role, modelName }: { role: string; modelName: string | null }) => saveUserLLMConfig(role, modelName),
    onSuccess: () => {
      setDraftModel(null)
      qc.invalidateQueries({ queryKey: ['user-llm-options'] })
      qc.invalidateQueries({ queryKey: ['ml-user-settings', 'chat-profile-defaults'] })
      addToast({ type: 'success', title: t('components.userLLMModel.toasts.saved') })
    },
    onError: () => {
      addToast({ type: 'error', title: t('components.userLLMModel.toasts.saveFailed'), duration: 0 })
    },
  })

  if (isLoading || isError || !options) {
    return null
  }

  const toolAgentOption: UserLLMRoleOption | undefined = options.find(opt => opt.role === 'tool_agent')
  if (!toolAgentOption) {
    return null
  }

  const hasApprovedAlternatives = toolAgentOption.approved_models.length > 0
  const hasSelectedOverride = Boolean(toolAgentOption.selected_model)
  // Zero-noise visibility: hide when neither approved alternatives nor a stored override exist.
  if (!hasApprovedAlternatives && !hasSelectedOverride) {
    return null
  }

  const savedValue = toolAgentOption.selected_model ?? ''
  const isStaleOverride = hasSelectedOverride && !toolAgentOption.selected_model_valid
  const currentValue = draftModel ?? (isStaleOverride ? '' : savedValue)
  const isDirty = draftModel !== null && draftModel !== savedValue

  const handleSave = () => {
    saveMutation.mutate({
      role: toolAgentOption.role,
      modelName: currentValue.trim() ? currentValue.trim() : null,
    })
  }

  const handleResetToDefault = () => {
    saveMutation.mutate({
      role: toolAgentOption.role,
      modelName: null,
    })
  }

  return (
    <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6 space-y-4">
      <div className="flex items-start justify-between gap-4">
        <div>
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
            {t('components.userLLMModel.title')}
          </h2>
          <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">
            {t('components.userLLMModel.description')}
          </p>
        </div>
        <div className="flex items-center gap-3 flex-shrink-0">
          {isDirty && (
            <button
              type="button"
              onClick={() => setDraftModel(null)}
              className="text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 underline cursor-pointer transition-colors"
            >
              {t('common.cancel')}
            </button>
          )}
          <button
            type="button"
            onClick={handleSave}
            disabled={!isDirty || saveMutation.isPending}
            className="px-4 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer transition-colors"
          >
            {saveMutation.isPending ? t('common.saving') : t('common.save')}
          </button>
        </div>
      </div>

      {isStaleOverride && (
        <div
          role="alert"
          className="rounded-lg border border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-950/30 p-3 flex flex-wrap items-center justify-between gap-3"
        >
          <p className="text-sm text-amber-800 dark:text-amber-300">
            {t('components.userLLMModel.staleWarning', {
              model: toolAgentOption.selected_model,
              defaultModel: toolAgentOption.default_model,
            })}
          </p>
          <button
            type="button"
            onClick={handleResetToDefault}
            disabled={saveMutation.isPending}
            className="cursor-pointer px-3 py-1.5 text-xs font-medium rounded-lg border border-amber-400 dark:border-amber-600 text-amber-900 dark:text-amber-200 hover:bg-amber-100 dark:hover:bg-amber-900/40 disabled:opacity-50 transition-colors whitespace-nowrap"
          >
            {t('components.userLLMModel.resetToDefault')}
          </button>
        </div>
      )}

      <div className="flex items-center justify-between gap-4">
        <label htmlFor={selectID} className="text-sm text-neutral-700 dark:text-neutral-300 flex-1">
          {t('components.userLLMModel.modelLabel')}
        </label>
        <select
          id={selectID}
          value={currentValue}
          onChange={e => setDraftModel(e.target.value)}
          className="text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-2.5 py-1.5"
        >
          <option value="">
            {t('components.userLLMModel.systemDefault', { model: toolAgentOption.default_model })}
          </option>
          {toolAgentOption.approved_models.map(modelName => (
            <option key={modelName} value={modelName}>
              {modelName}
            </option>
          ))}
        </select>
      </div>
    </section>
  )
}
