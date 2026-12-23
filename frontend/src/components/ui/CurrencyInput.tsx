import { useId, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import SearchableEnumInput from '@/components/gear/inputs/SearchableEnumInput'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { currencyChoices, parseCurrency } from '@/lib/currency'

interface Props {
  /** Id for a label outside; the field finds its currency by name or code. */
  id?: string
  value: string
  onChange: (code: string) => void
  /** Offers "no currency" under this name. */
  emptyLabel?: string
  required?: boolean
  disabled?: boolean
  /** The lower height of the workshop dialogs' fields. */
  compact?: boolean
}

/** Searchable choice of a currency. A stored text that is no currency stays visible and is refused right here. */
export function CurrencyInput({ id, value, onChange, emptyLabel, required, disabled, compact }: Props) {
  const { t, i18n } = useTranslation()
  const generated = useId()
  const language = supportedLanguageFrom(i18n.language)
  const options = useMemo(() => {
    const choices = currencyChoices(language).map(({ code, label }) => ({ key: code, label }))
    if (emptyLabel) choices.unshift({ key: '', label: emptyLabel })
    return choices.map(({ key, label }) => ({ key, labelDe: label, labels: { de: label, [language]: label } }))
  }, [language, emptyLabel])
  const invalid = !!value && !parseCurrency(value)
  const errorId = `${id ?? generated}-error`
  return (
    <>
      <SearchableEnumInput
        id={id ?? generated}
        value={value}
        options={options}
        onChange={onChange}
        placeholder={t('common.currency.choose')}
        required={required}
        disabled={disabled}
        compact={compact}
        errorId={invalid ? errorId : undefined}
      />
      {invalid && (
        <p id={errorId} role="alert" className="mt-1 text-sm text-rose-700 dark:text-rose-300">
          {t('common.currency.unknown', { value })}
        </p>
      )}
    </>
  )
}
