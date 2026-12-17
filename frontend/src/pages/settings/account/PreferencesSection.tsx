import { useState } from 'react'
import { Check } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import CountryFlag from '@/components/CountryFlag'
import { SettingsSection as Section } from '@/components/ui/SettingsSection'
import { getLanguageAccessibleName, LANGUAGE_OPTIONS, type SupportedLanguage } from '@/i18n/languages'
import type { UnitSystem } from '@/lib/units'
import { useUser } from '@/providers/UserProvider'

export default function PreferencesSection() {
  const { t } = useTranslation()
  const { locale, setLocale, units, setUnits } = useUser()
  const [savingLocale, setSavingLocale] = useState<SupportedLanguage | null>(null)
  const [savingUnits, setSavingUnits] = useState<UnitSystem | null>(null)
  const unitOptions: UnitSystem[] = ['metric', 'imperial']
  const unitDetailKeys = ['distanceElevation', 'weight', 'temperature', 'speed', 'pace']

  const handleLocaleChange = async (nextLocale: SupportedLanguage) => {
    if (savingLocale) return
    setSavingLocale(nextLocale)
    try {
      await setLocale(nextLocale)
    } finally {
      setSavingLocale(null)
    }
  }

  const handleUnitChange = async (nextUnits: UnitSystem) => {
    if (nextUnits === units || savingUnits) return
    setSavingUnits(nextUnits)
    try {
      await setUnits(nextUnits)
    } finally {
      setSavingUnits(null)
    }
  }

  return (
    <Section title={t('account.preferences.title')} description={t('account.preferences.description')}>
      <div className="space-y-2">
        <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('account.preferences.languageLabel')}
        </p>
        <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-5">
          {LANGUAGE_OPTIONS.map(option => {
            const selected = option.code === locale
            return (
              <button
                key={option.code}
                type="button"
                aria-label={getLanguageAccessibleName(option)}
                aria-pressed={selected}
                disabled={savingLocale !== null}
                onClick={() => {
                  void handleLocaleChange(option.code)
                }}
                className={[
                  'flex min-h-12 items-center gap-2 rounded-lg border px-3 py-2 text-left text-sm transition-colors disabled:opacity-60 disabled:cursor-wait',
                  selected
                    ? 'border-accent-DEFAULT bg-accent-DEFAULT text-white'
                    : 'border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800',
                ].join(' ')}
              >
                <CountryFlag code={option.flagCountryCode} decorative className="text-lg shrink-0" />
                <span className="min-w-0 flex-1 truncate">{option.nativeLabel}</span>
                {selected && <Check className="h-4 w-4 shrink-0" aria-hidden="true" />}
              </button>
            )
          })}
        </div>
      </div>

      <div className="space-y-2">
        <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('account.preferences.unitsLabel')}
        </p>
        <div className="grid gap-2 sm:grid-cols-2">
          {unitOptions.map(option => {
            const selected = option === units
            return (
              <button
                key={option}
                type="button"
                aria-pressed={selected}
                disabled={savingUnits !== null}
                onClick={() => {
                  void handleUnitChange(option)
                }}
                className={[
                  'rounded-lg border px-4 py-3 text-left text-sm transition-colors disabled:opacity-60 disabled:cursor-wait',
                  selected
                    ? 'border-accent-DEFAULT bg-accent-DEFAULT text-white'
                    : 'border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800',
                ].join(' ')}
              >
                <span className="block font-medium">{t(`units.${option}`)}</span>
                <span
                  className={[
                    'mt-1 block text-xs leading-5',
                    selected ? 'text-white/85' : 'text-neutral-500 dark:text-neutral-400',
                  ].join(' ')}
                >
                  {unitDetailKeys.map(key => (
                    <span key={key} className="block">
                      {t(`units.${option}Details.${key}`)}
                    </span>
                  ))}
                </span>
              </button>
            )
          })}
        </div>
      </div>
    </Section>
  )
}
