import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchLLMConfig, saveLLMRole, type LLMSystemConfig } from '@/api/llmSettings'
import Toggle from '@/components/Toggle'
import LLMWriteTrustLimit from '@/components/LLMWriteTrustLimit'
import { EvaluationSummary, useLLMOperations } from './LLMEvaluation'
import LLMConfigCard from './llm-settings/LLMConfigCard'
import OcrPromptsSection from './llm-settings/OcrPromptsSection'
import {
  type Draft,
  fromSaved,
  isManagedRole,
  ROLE_ORDER,
  sameConnection,
  parseContextWindowInput,
} from './llm-settings/llmConfigForm'
import { type SaveFeedback, mutationErrorMessage } from './llm-settings/llmFeedback'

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
