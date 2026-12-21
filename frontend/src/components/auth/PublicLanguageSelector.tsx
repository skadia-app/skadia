import { useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { updateMe } from '@/api/auth'
import CountryFlag from '@/components/CountryFlag'
import { setLanguagePreference } from '@/i18n/i18n'
import { getLanguageAccessibleName, LANGUAGE_OPTIONS, type SupportedLanguage } from '@/i18n/languages'
import { restoreSessionQuietly } from '@/lib/auth'
import { cn } from '@/lib/utils'

/**
 * Language picker for pages reachable without a session. The choice is saved
 * immediately and the page switches once the catalog is ready. If a session exists
 * (probed quietly, since public pages do not restore it themselves, e.g. an
 * email link opened in a new tab) the choice is also saved to the profile like
 * the in-app selector, because the profile locale would otherwise override it
 * on the next load. Profile saves run one at a time and only the latest choice
 * is sent, so quick clicks cannot leave the UI and the profile out of sync.
 */
export default function PublicLanguageSelector({
  className,
  localOnly = false,
}: {
  className?: string
  localOnly?: boolean
}) {
  const { t, i18n } = useTranslation()
  const queryClient = useQueryClient()
  const current = i18n.language.split('-')[0]
  const latestChoice = useRef(0)
  const saveQueue = useRef<Promise<void>>(Promise.resolve())

  async function saveToProfile(language: SupportedLanguage, choice: number) {
    if (choice !== latestChoice.current) return
    try {
      if (!(await restoreSessionQuietly()) || choice !== latestChoice.current) return
      const me = await updateMe({ locale: language })
      if (choice === latestChoice.current) queryClient.setQueryData(['me'], me)
    } catch {
      // The page keeps the chosen language; the profile keeps its previous locale.
    }
  }

  function selectLanguage(language: SupportedLanguage) {
    const choice = ++latestChoice.current
    void setLanguagePreference(language)
    if (localOnly) return
    saveQueue.current = saveQueue.current.then(() => saveToProfile(language, choice))
  }

  return (
    <div role="group" aria-label={t('common.language')} className={cn('flex items-center gap-1', className)}>
      {LANGUAGE_OPTIONS.map(option => {
        const selected = option.code === current
        return (
          <button
            key={option.code}
            type="button"
            title={option.nativeLabel}
            aria-label={getLanguageAccessibleName(option)}
            aria-pressed={selected}
            onClick={() => selectLanguage(option.code)}
            className={cn(
              'flex h-8 w-8 cursor-pointer items-center justify-center rounded-md transition-colors',
              'focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT',
              selected
                ? 'bg-neutral-100 ring-1 ring-neutral-300 dark:bg-neutral-800 dark:ring-neutral-600'
                : 'opacity-70 hover:bg-neutral-100 hover:opacity-100 dark:hover:bg-neutral-800',
            )}
          >
            <CountryFlag code={option.flagCountryCode} decorative className="text-lg" />
          </button>
        )
      })}
    </div>
  )
}
