import { useEffect, useId, useRef, useState } from 'react'
import { useMutation, useMutationState, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchEnrichmentSettings, updateEnrichmentSettings } from '@/api/enrichment'
import type { EnrichmentSettings } from '@/api/types'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { useToast } from '@/lib/toast'

type PromptKey = 'ocr_invoice_prompt' | 'ocr_gear_prompt'
interface PromptEdit {
  key: PromptKey
  value: string | null
}

const mutationKey = ['ocr-prompts']
const pendingFilters = { mutationKey, exact: true, status: 'pending' } as const

export default function OcrPromptsSection() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const id = useId()
  const [localPrompts, setLocalPrompts] = useState<Record<string, string>>({})
  const [errors, setErrors] = useState<Record<string, string | undefined>>({})
  const localPending = useRef<Partial<Record<PromptKey, PromptEdit>>>({})
  // The mutation cache survives closing and reopening the settings section.
  const pendingEdits = useMutationState({
    filters: pendingFilters,
    select: mutation => mutation.state.variables as PromptEdit | undefined,
  })
  function readPendingEdit(key: PromptKey) {
    return queryClient
      .getMutationCache()
      .findAll(pendingFilters)
      .map(m => m.state.variables as PromptEdit | undefined)
      .reverse()
      .find(edit => edit?.key === key)
  }

  const { data: settings } = useQuery({
    queryKey: ['enrichment-settings'],
    queryFn: fetchEnrichmentSettings,
  })

  const { addToast } = useToast()
  const shown = useRef(false)
  useEffect(() => {
    shown.current = true
    return () => {
      shown.current = false
    }
  }, [])
  const mut = useMutation({
    // Responses contain all settings, so saves of either field must keep their order.
    mutationKey,
    scope: { id: 'ocr-prompts' },
    mutationFn: ({ key, value }: PromptEdit) => updateEnrichmentSettings({ [key]: value }),
    onSuccess: updated => queryClient.setQueryData(['enrichment-settings'], updated),
    // Reaches someone who has left the page; until then the note below the field says it.
    onError: (error, edit) => {
      if (shown.current || readPendingEdit(edit.key) !== edit) return
      addToast({
        type: 'error',
        title: t('llmSettings.ocr.title'),
        message: t('llmSettings.saveFailed', { error: error.message }),
        duration: 0,
      })
    },
  })

  function dropDraft(key: string, draft: string | undefined) {
    setLocalPrompts(prev => {
      // Text typed since then stays.
      if (!(key in prev) || prev[key] !== draft) return prev
      const next = { ...prev }
      delete next[key]
      return next
    })
  }

  // The typed text stays in the field until it is saved.
  async function save(key: PromptKey, value: string | null, draft: string | undefined) {
    const edit = { key, value }
    localPending.current[key] = edit
    setErrors(prev => ({ ...prev, [key]: undefined }))
    try {
      await mut.mutateAsync(edit)
    } catch (err) {
      if (localPending.current[key] !== edit) return
      delete localPending.current[key]
      setErrors(prev => ({ ...prev, [key]: err instanceof Error ? err.message : String(err) }))
      return
    }
    if (localPending.current[key] !== edit) return
    delete localPending.current[key]
    dropDraft(key, draft)
  }

  if (!settings) return null

  const effectivePrompts = { ...settings }
  for (const edit of pendingEdits) {
    if (edit) effectivePrompts[edit.key] = edit.value
  }

  const fields = [
    { key: 'ocr_invoice_prompt' as const, label: t('llmSettings.ocr.invoice') },
    { key: 'ocr_gear_prompt' as const, label: t('llmSettings.ocr.gearDocuments') },
  ]

  return (
    <SettingsSection title={t('llmSettings.ocr.title')} description={t('llmSettings.ocr.description')}>
      {fields.map(({ key, label }) => (
        <div key={key} className="space-y-2" role="group" aria-labelledby={`${id}-${key}`}>
          <h3 id={`${id}-${key}`} className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {label}
          </h3>
          <textarea
            aria-labelledby={`${id}-${key}`}
            value={localPrompts[key] ?? effectivePrompts[key] ?? ''}
            placeholder={t('llmSettings.ocr.placeholder')}
            onChange={e => setLocalPrompts(prev => ({ ...prev, [key]: e.target.value }))}
            onBlur={e => {
              const val = e.target.value || null
              const waiting = readPendingEdit(key)
              if (waiting) {
                // The cached value can still predate the pending save, including a change back to it.
                if (val !== waiting.value) void save(key, val, e.target.value)
                else if (localPending.current[key] !== waiting) dropDraft(key, e.target.value)
              } else if (
                val !== (queryClient.getQueryData<EnrichmentSettings>(['enrichment-settings'])?.[key] ?? null)
              ) {
                void save(key, val, e.target.value)
              } else {
                setErrors(prev => ({ ...prev, [key]: undefined }))
                dropDraft(key, e.target.value)
              }
            }}
            rows={6}
            className="w-full text-sm font-mono bg-neutral-50 dark:bg-neutral-900 border border-neutral-300 dark:border-neutral-700 rounded-lg p-3 resize-y text-neutral-900 dark:text-neutral-100 focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
          />
          {errors[key] && (
            <p role="alert" className="text-sm text-red-600 dark:text-red-400">
              {t('llmSettings.saveFailed', { error: errors[key] })}
            </p>
          )}
          {effectivePrompts[key] && (
            <button
              onClick={() => void save(key, null, localPrompts[key])}
              className="cursor-pointer text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 transition-colors"
            >
              {t('settings.adminSystem.actions.reset')}
            </button>
          )}
        </div>
      ))}
    </SettingsSection>
  )
}
