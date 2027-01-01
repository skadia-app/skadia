import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { useDictation } from '@/components/dictation/dictationContext'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { type SpeechLanguageChoice, useSpeechLanguage } from '@/hooks/useSpeechLanguage'
import { LANGUAGE_OPTIONS } from '@/i18n/languages'
import { useToast } from '@/lib/toast'

const PREFIX = 'settings.speechLanguage'

/** The language the account dictates in. Only there where dictation is. */
export function SpeechLanguageSection() {
  const { t } = useTranslation()
  const selectId = useId()
  const hintId = useId()
  const { addToast } = useToast()
  const { choice, isLoaded, save, isSaving } = useSpeechLanguage()
  if ((useDictation()?.availability ?? 'hidden') === 'hidden') return null

  return (
    <SettingsSection title={t(`${PREFIX}.title`)} description={t(`${PREFIX}.description`)}>
      <div className="space-y-1.5">
        <label htmlFor={selectId} className="block text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t(`${PREFIX}.label`)}
        </label>
        <select
          id={selectId}
          value={choice}
          disabled={!isLoaded || isSaving}
          aria-describedby={choice === 'auto' ? hintId : undefined}
          onChange={e =>
            save(e.target.value as SpeechLanguageChoice, {
              onError: () => addToast({ type: 'error', title: t(`${PREFIX}.saveFailed`), duration: 0 }),
            })
          }
          className="w-full max-w-xs rounded-lg border border-neutral-300 bg-white px-3 py-2 text-sm text-neutral-900 focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:opacity-50 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
        >
          <option value="interface">{t(`${PREFIX}.interface`)}</option>
          <option value="auto">{t(`${PREFIX}.auto`)}</option>
          {LANGUAGE_OPTIONS.map(({ code, nativeLabel }) => (
            <option key={code} value={code}>
              {nativeLabel}
            </option>
          ))}
        </select>
        {choice === 'auto' && (
          <p id={hintId} className="text-xs text-neutral-500 dark:text-neutral-400">
            {t(`${PREFIX}.autoHint`)}
          </p>
        )}
      </div>
    </SettingsSection>
  )
}
