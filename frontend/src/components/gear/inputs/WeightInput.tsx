import { type ComponentProps, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { decimalPattern, parseDecimal } from '@/lib/decimalInput'
import { technicalNumber, weightGrams, weightNumber } from '@/lib/technicalUnits'
import { useUser } from '@/providers/UserProvider'
import { DecimalReading } from './DecimalReading'

/**
 * The weight of equipment or a part: whole grams, or pounds for accounts with imperial units. `value` and `onChange`
 * carry grams. The typed text stays as it is while the field holds the weight it stands for.
 */
export default function WeightInput({
  value,
  onChange,
  ...input
}: {
  value: number | undefined
  onChange: (grams: number | undefined) => void
} & Pick<ComponentProps<'input'>, 'id' | 'className' | 'placeholder' | 'aria-label'>) {
  const { t, i18n } = useTranslation()
  const { units } = useUser()
  const [typed, setTyped] = useState<{ text: string; grams?: number }>()
  const whole = units === 'metric'
  const current = typed && typed.grams === value ? typed.text : undefined
  const text = current ?? (value === undefined ? '' : technicalNumber(weightNumber(value, units), i18n.language, false))
  const invalid = !!current?.trim() && value === undefined
  const problem = invalid ? t(whole ? 'unitNumberInput.invalidWhole' : 'unitNumberInput.invalid') : ''
  return (
    <>
      <input
        {...input}
        type="text"
        inputMode={whole ? 'numeric' : 'decimal'}
        pattern={whole ? '\\d+' : decimalPattern}
        value={text}
        aria-invalid={invalid || undefined}
        ref={element => element?.setCustomValidity(problem)}
        onChange={event => {
          const next = event.target.value
          const readable = !whole || /^\d+$/.test(next.trim())
          const grams = readable ? weightGrams(parseDecimal(next), units) : undefined
          setTyped({ text: next, grams })
          onChange(grams)
        }}
      />
      {!whole && <DecimalReading text={current} />}
    </>
  )
}
