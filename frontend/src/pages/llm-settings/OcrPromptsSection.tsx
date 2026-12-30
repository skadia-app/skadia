import { useId, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchEnrichmentSettings, updateEnrichmentSettings } from '@/api/enrichment'
import type { EnrichmentSettings } from '@/api/types'
import { SettingsSection } from '@/components/ui/SettingsSection'

export default function OcrPromptsSection() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const id = useId()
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
    <SettingsSection title={t('llmSettings.ocr.title')} description={t('llmSettings.ocr.description')}>
      {fields.map(({ key, label }) => (
        <div key={key} className="space-y-2" role="group" aria-labelledby={`${id}-${key}`}>
          <h3 id={`${id}-${key}`} className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {label}
          </h3>
          <textarea
            aria-labelledby={`${id}-${key}`}
            value={localPrompts[key] ?? settings[key] ?? ''}
            placeholder={t('llmSettings.ocr.placeholder')}
            onChange={e => setLocalPrompts(prev => ({ ...prev, [key]: e.target.value }))}
            onBlur={e => {
              const val = e.target.value || null
              if (val !== (settings[key] ?? null)) {
                mut.mutate({ [key]: val })
              }
              setLocalPrompts(prev => {
                if (!(key in prev)) return prev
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
    </SettingsSection>
  )
}
