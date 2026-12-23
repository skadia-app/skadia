import { useTranslation } from 'react-i18next'
import { inputClass } from '../controls'
import { NumberField } from '../NumberField'
import { useAmountProblem, withCurrencyDigits } from './amountProblem'
import { parseAmount } from './ledgerCommands'

/** An amount of money in the notation of the language, kept exactly; says when the text is no amount. */
export function AmountField({
  value,
  onChange,
  currency,
  recorded,
  disabled,
  describedBy,
}: {
  value: string
  onChange: (value: string) => void
  currency: string
  /** The amount as it was recorded; it may have more decimals than the currency. */
  recorded?: string
  disabled?: boolean
  describedBy?: string
}) {
  const { t } = useTranslation()
  const amountProblem = useAmountProblem()
  const problem = value.trim() ? amountProblem(value, currency, recorded) : undefined
  return (
    <>
      <NumberField
        className={inputClass}
        required
        disabled={disabled}
        value={value}
        onChange={onChange}
        exact={{
          parse: parseAmount,
          hint: t('workshop.costs.fields.amountInvalid'),
          settled: amount => withCurrencyDigits(amount, currency),
        }}
        aria-invalid={!!problem}
        aria-describedby={describedBy}
      />
      {problem && (
        <span role="alert" className="block text-xs text-rose-700 dark:text-rose-300">
          {problem}
        </span>
      )}
    </>
  )
}
