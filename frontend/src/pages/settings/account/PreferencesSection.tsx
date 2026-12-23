import { useId, useMemo, useState } from 'react'
import { Check } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import CountryFlag from '@/components/CountryFlag'
import { CurrencyInput } from '@/components/ui/CurrencyInput'
import { SettingsSection as Section } from '@/components/ui/SettingsSection'
import { getLanguageAccessibleName, LANGUAGE_OPTIONS, type SupportedLanguage } from '@/i18n/languages'
import { browserTimeZone, canonicalTimeZone, supportedTimeZones } from '@/lib/taskSchedule'
import { useToast } from '@/lib/toast'
import type { UnitSystem } from '@/lib/units'
import { useUser } from '@/providers/UserProvider'
import { getAccountErrorMessage } from './accountErrorMessage'

export default function PreferencesSection() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const { user, locale, setLocale, units, setUnits, setCurrency, timezone, setTimezone } = useUser()
  const currency = user?.currency ?? ''
  const currencyId = useId()
  const [savingCurrency, setSavingCurrency] = useState(false)
  const [savingLocale, setSavingLocale] = useState<SupportedLanguage | null>(null)
  const [savingUnits, setSavingUnits] = useState<UnitSystem | null>(null)
  const [savingTimezone, setSavingTimezone] = useState(false)
  const [timezoneDraft, setTimezoneDraft] = useState<string | null>(null)
  const timezoneId = useId()
  const currentTimezone = timezone || 'UTC'
  const selectedTimezone = timezoneDraft ?? currentTimezone
  const detectedTimezone = useMemo(() => browserTimeZone(), [])
  const zones = useMemo(() => supportedTimeZones(currentTimezone), [currentTimezone])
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

  const showSaveError = (err: unknown) => addToast({ type: 'error', title: getAccountErrorMessage(err), duration: 0 })

  const handleCurrencyChange = async (code: string) => {
    if (code === currency || savingCurrency) return
    setSavingCurrency(true)
    try {
      await setCurrency(code)
    } catch (err) {
      showSaveError(err)
    } finally {
      setSavingCurrency(false)
    }
  }

  const handleTimezoneChange = async (nextTimezone: string) => {
    if (!nextTimezone || nextTimezone === currentTimezone || savingTimezone) return
    setSavingTimezone(true)
    // The list shows the zone being saved, also when the browser button chose it.
    setTimezoneDraft(nextTimezone)
    try {
      await setTimezone(nextTimezone)
      // Keep another zone the user selected while this one was being saved.
      setTimezoneDraft(draft => (draft === nextTimezone ? null : draft))
      addToast({ type: 'success', title: t('account.preferences.timezoneSaved') })
    } catch (err) {
      showSaveError(err)
    } finally {
      setSavingTimezone(false)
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

      <div className="space-y-2">
        <label htmlFor={currencyId} className="block text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('account.preferences.currencyLabel')}
        </label>
        <div className="max-w-sm">
          <CurrencyInput
            id={currencyId}
            value={currency}
            onChange={code => void handleCurrencyChange(code)}
            emptyLabel={t('account.preferences.currencyNone')}
            disabled={savingCurrency}
          />
        </div>
        <p className="text-xs leading-5 text-neutral-500 dark:text-neutral-400">
          {t('account.preferences.currencyHelp')}
        </p>
      </div>

      <div className="space-y-2">
        <label htmlFor={timezoneId} className="block text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('account.preferences.timezoneLabel')}
        </label>
        <div className="flex flex-wrap items-center gap-2">
          <select
            id={timezoneId}
            value={selectedTimezone}
            aria-busy={savingTimezone}
            onChange={e => setTimezoneDraft(e.target.value)}
            className="min-w-56 rounded-lg border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-3 py-1.5 text-sm text-neutral-900 dark:text-neutral-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
          >
            {zones.map(z => (
              <option key={z} value={z}>
                {z}
              </option>
            ))}
          </select>
          <button
            type="button"
            disabled={savingTimezone || selectedTimezone === currentTimezone}
            onClick={() => {
              void handleTimezoneChange(selectedTimezone)
            }}
            className="rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {t('account.preferences.saveTimezone')}
          </button>
          {canonicalTimeZone(detectedTimezone) !== canonicalTimeZone(currentTimezone) && (
            <button
              type="button"
              disabled={savingTimezone}
              onClick={() => {
                void handleTimezoneChange(detectedTimezone)
              }}
              className="rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            >
              {t('account.preferences.useBrowserTimezone', { timezone: detectedTimezone })}
            </button>
          )}
        </div>
        <p className="text-xs leading-5 text-neutral-500 dark:text-neutral-400">
          {t('account.preferences.timezoneHint')}
        </p>
      </div>
    </Section>
  )
}
