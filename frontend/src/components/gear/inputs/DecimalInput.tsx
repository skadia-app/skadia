import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { parseSignedDecimal, signedDecimalPattern } from '@/lib/decimalInput'
import { technicalNumber } from '@/lib/technicalUnits'
import { DecimalReading } from './DecimalReading'

/**
 * A number in the notation of the language. The typed text stays as it is
 * while the field holds the number it stands for.
 */
export default function DecimalInput({
  id,
  value,
  onChange,
  disabled,
  placeholder,
  className,
  describedBy,
}: {
  id?: string
  value: number | null
  onChange: (value: number | null) => void
  disabled?: boolean
  placeholder?: string
  className?: string
  describedBy?: string
}) {
  const { t, i18n } = useTranslation()
  const [typed, setTyped] = useState<{ text: string; value: number | null }>()
  const current = typed && typed.value === value ? typed.text : undefined
  const text = current ?? (value === null ? '' : technicalNumber(value, i18n.language, false))
  const invalid = !!current?.trim() && value === null
  return (
    <div className="min-w-0 flex-1">
      <input
        id={id}
        type="text"
        inputMode="decimal"
        pattern={signedDecimalPattern}
        value={text}
        disabled={disabled}
        placeholder={placeholder}
        aria-invalid={invalid || undefined}
        aria-describedby={describedBy}
        ref={element => element?.setCustomValidity(invalid ? t('unitNumberInput.invalid') : '')}
        onChange={e => {
          const number = parseSignedDecimal(e.target.value)
          const next = Number.isFinite(number) ? number : null
          setTyped({ text: e.target.value, value: next })
          onChange(next)
        }}
        className={`w-full ${className ?? ''}`}
      />
      <DecimalReading text={current} />
    </div>
  )
}
