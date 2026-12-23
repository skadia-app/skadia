import { useState, type ComponentProps } from 'react'
import { useTranslation } from 'react-i18next'
import { decimalPattern, parseSignedDecimal, signedDecimalPattern } from '@/lib/decimalInput'
import { DecimalReading } from '../inputs/DecimalReading'

const plainNumber = /^-?\d+(\.\d+)?$/

function decimalSeparator(language: string) {
  return new Intl.NumberFormat(language).formatToParts(1.5).find(part => part.type === 'decimal')?.value ?? '.'
}

/**
 * A number typed in the notation of the language. Native number fields read
 * "2.000" as 2 without a word; this one takes either decimal separator, says
 * how it read a doubtful one and accepts no separator at all in whole numbers.
 *
 * `value` and `onChange` carry the number as plain text ("1.5"), or the typed
 * text as long as it is no number; the form cannot be sent then.
 */
export function NumberField({
  value,
  onChange,
  whole,
  signed,
  min,
  max,
  exact,
  onBlur,
  ...input
}: {
  value: string
  onChange: (value: string) => void
  /** Only whole numbers, e.g. a count. */
  whole?: boolean
  /** Negative numbers are possible. */
  signed?: boolean
  min?: number
  max?: number
  /**
   * Reads the text itself, for numbers that keep more digits than a JavaScript
   * number or allow separators for thousands; `hint` says what is expected.
   */
  exact?: {
    parse: (text: string) => string | undefined
    hint: string
    /** How the number is written once it is no longer edited, as plain text; it may only add zeros. */
    settled?: (value: string) => string
  }
} & Omit<ComponentProps<'input'>, 'value' | 'onChange' | 'type' | 'min' | 'max' | 'step' | 'pattern' | 'ref'>) {
  const { t, i18n } = useTranslation()
  const [typed, setTyped] = useState<{ text: string; value: string; invalid: boolean }>()
  // An owner that stores numbers cannot give back text that is none.
  const own = typed && (typed.value === value || (typed.invalid && value === '' && !exact)) ? typed : undefined
  const separator = decimalSeparator(i18n.language)
  const text =
    own?.text ?? (plainNumber.test(value) ? (exact?.settled?.(value) ?? value).replace('.', separator) : value)

  /** The number as plain text; nothing when the text is none. */
  const plain = (raw: string) => {
    if (exact) return exact.parse(raw)
    const number = read(raw)
    return Number.isNaN(number) ? undefined : String(number)
  }
  const read = (raw: string) => {
    const typedText = raw.trim()
    if (whole && !/^\d+$/.test(typedText)) return Number.NaN
    const number = parseSignedDecimal(typedText)
    return !signed && number < 0 ? Number.NaN : number
  }
  const problem = () => {
    if (!text.trim()) return ''
    if (exact) return exact.parse(text) === undefined ? exact.hint : ''
    const number = read(text)
    const format = new Intl.NumberFormat(i18n.language, { maximumFractionDigits: 6 })
    if (Number.isNaN(number)) return t(whole ? 'unitNumberInput.invalidWhole' : 'unitNumberInput.invalid')
    if (min !== undefined && number < min) return t('unitNumberInput.atLeast', { value: format.format(min) })
    if (max !== undefined && number > max) return t('unitNumberInput.atMost', { value: format.format(max) })
    return ''
  }

  return (
    <>
      <input
        {...input}
        type="text"
        inputMode={whole ? 'numeric' : 'decimal'}
        pattern={exact ? undefined : whole ? '\\d+' : signed ? signedDecimalPattern : decimalPattern}
        value={text}
        ref={element => element?.setCustomValidity(problem())}
        onChange={event => {
          const next = event.target.value
          const number = next.trim() ? plain(next) : ''
          const invalid = number === undefined
          const result = number ?? next
          setTyped({ text: next, value: result, invalid })
          onChange(result)
        }}
        onBlur={event => {
          if (exact?.settled && !own?.invalid) setTyped(undefined)
          onBlur?.(event)
        }}
      />
      {!whole && <DecimalReading text={own?.text} />}
    </>
  )
}
