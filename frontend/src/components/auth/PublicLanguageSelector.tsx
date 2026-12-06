import { useTranslation } from 'react-i18next'
import CountryFlag from '@/components/CountryFlag'
import { setLanguagePreference } from '@/i18n/i18n'
import { getLanguageAccessibleName, LANGUAGE_OPTIONS } from '@/i18n/languages'
import { cn } from '@/lib/utils'

/**
 * Language picker for pages shown before sign-in. It only changes the browser's
 * saved language; the signed-in profile locale is applied once the user loads.
 */
export default function PublicLanguageSelector({ className }: { className?: string }) {
  const { t, i18n } = useTranslation()
  const current = i18n.language.split('-')[0]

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
            onClick={() => {
              void setLanguagePreference(option.code)
            }}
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
