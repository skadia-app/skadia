import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { deleteLLMModelEval, type LLMModelInfo, type LLMSystemConfig } from '@/api/llmSettings'
import type { LLMOperations } from '../LLMEvaluation'
import { assessmentWriteError } from './llmFeedback'

interface AlternateModelEntry {
  modelName: string
  state: 'approved' | 'failed' | 'stale'
  effortOmitted?: boolean
}

const STATE_PRESENTATION = {
  approved: {
    label: 'llmSettings.alternateModels.statusApproved',
    classes: 'bg-green-100 dark:bg-green-900/40 text-green-700 dark:text-green-300',
  },
  failed: {
    label: 'llmSettings.alternateModels.statusFailed',
    classes: 'bg-rose-100 dark:bg-rose-900/40 text-rose-700 dark:text-rose-300',
  },
  stale: {
    label: 'llmSettings.alternateModels.statusStale',
    classes: 'bg-amber-100 dark:bg-amber-900/40 text-amber-700 dark:text-amber-300',
  },
} as const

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

export default function ToolAgentAlternateModelsSection({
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
                      className={`px-1.5 py-0.5 rounded text-[11px] whitespace-nowrap ${STATE_PRESENTATION[entry.state].classes}`}
                    >
                      {t(STATE_PRESENTATION[entry.state].label)}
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
