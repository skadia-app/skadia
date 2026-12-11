import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { WRITE_TRUST_LEVELS, type WriteTrustLevel } from '@/api/chat'
import { fetchWriteTrustLimit, saveWriteTrustLimit } from '@/api/llmSettings'
import { WRITE_TRUST_QUERY_KEY } from '@/components/ChatWriteTrustSettings'
import { SettingsSection } from '@/components/ui/SettingsSection'

const LIMIT_QUERY_KEY = ['admin-write-trust-limit'] as const

// Instance-wide cap for the write-trust level users may choose in the chat
// settings.
export default function LLMWriteTrustLimit() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { data, isLoading, isError } = useQuery({ queryKey: LIMIT_QUERY_KEY, queryFn: fetchWriteTrustLimit })

  const mutation = useMutation({
    mutationFn: (level: WriteTrustLevel) => saveWriteTrustLimit(level),
    onSuccess: saved => {
      queryClient.setQueryData(LIMIT_QUERY_KEY, saved)
      // User settings show this cap.
      void queryClient.invalidateQueries({ queryKey: WRITE_TRUST_QUERY_KEY })
    },
  })

  return (
    <SettingsSection
      title={t('llmSettings.writeTrustLimit.title')}
      description={t('llmSettings.writeTrustLimit.description')}
      className="space-y-3"
    >
      {isLoading && <p className="text-sm text-neutral-500">{t('common.loading')}</p>}
      {isError && (
        <p role="alert" className="text-sm text-red-500 dark:text-red-400">
          {t('llmSettings.writeTrustLimit.loadError')}
        </p>
      )}
      {data && (
        <fieldset className="space-y-2" disabled={mutation.isPending}>
          <legend className="sr-only">{t('llmSettings.writeTrustLimit.title')}</legend>
          {WRITE_TRUST_LEVELS.map(level => (
            <label
              key={level}
              className={`flex cursor-pointer items-start gap-3 rounded-lg border px-3 py-2 ${
                data.max_auto_confirm_level === level
                  ? 'border-accent-DEFAULT bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15'
                  : 'border-neutral-200 dark:border-neutral-700'
              }`}
            >
              <input
                type="radio"
                name="write-trust-limit"
                className="mt-1 accent-accent-DEFAULT"
                checked={data.max_auto_confirm_level === level}
                onChange={() => {
                  if (level !== data.max_auto_confirm_level) mutation.mutate(level)
                }}
              />
              <span className="min-w-0">
                <span className="block text-sm font-medium text-neutral-900 dark:text-neutral-100">
                  {t(`llmSettings.writeTrustLimit.levels.${level}.label`)}
                  {level === data.default_level && (
                    <span className="ml-2 text-xs font-normal text-neutral-500 dark:text-neutral-400">
                      {t('llmSettings.writeTrustLimit.defaultBadge')}
                    </span>
                  )}
                </span>
                <span className="mt-0.5 block text-xs text-neutral-500 dark:text-neutral-400">
                  {t(`llmSettings.writeTrustLimit.levels.${level}.description`)}
                </span>
              </span>
            </label>
          ))}
        </fieldset>
      )}
      {data && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400">
          {t('llmSettings.writeTrustLimit.defaultHint', {
            level: t(`llmSettings.writeTrustLimit.levels.${data.default_level}.label`),
          })}
        </p>
      )}
      {mutation.isError && (
        <p role="alert" className="text-sm text-red-500 dark:text-red-400">
          {t('llmSettings.writeTrustLimit.saveFailed')}
        </p>
      )}
      {mutation.isSuccess && !mutation.isPending && (
        <p role="status" className="text-sm text-green-700 dark:text-green-400">
          {t('llmSettings.writeTrustLimit.saved')}
        </p>
      )}
    </SettingsSection>
  )
}
