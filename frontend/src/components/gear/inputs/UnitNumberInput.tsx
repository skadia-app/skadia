import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { convertUnit, unitLabel } from '@/lib/technicalUnits'
import { cn } from '@/lib/utils'
import { inputClass } from '../workshop/controls'
import DecimalInput from './DecimalInput'

const STRINGS = {
  numberPlaceholder: '0',
} as const

export interface UnitNumberValue {
  value: number | null
  unit: string
}

export interface UnitNumberInputProps {
  id?: string
  value: UnitNumberValue | null
  allowedUnits: string[]
  onChange: (value: UnitNumberValue) => void
  disabled?: boolean
}

export default function UnitNumberInput({ id, value, allowedUnits, onChange, disabled = false }: UnitNumberInputProps) {
  const { t } = useTranslation()
  const inputId = id ?? 'unit-number-input'
  const currentUnit = value?.unit ?? allowedUnits[0] ?? ''
  const currentNumber = value?.value ?? null
  const isSingleUnit = allowedUnits.length === 1

  // Set after a switch between units that do not convert, until a value is entered again.
  const [reenterIn, setReenterIn] = useState<string>()
  const reenter = currentNumber === null && reenterIn === currentUnit
  const hintId = `${inputId}-hint`

  function handleUnitChange(unit: string) {
    const converted = currentNumber === null ? null : convertUnit(currentNumber, currentUnit, unit)
    if (currentNumber !== null) setReenterIn(converted === null ? unit : undefined)
    else if (reenter) setReenterIn(unit)
    onChange({ value: converted, unit })
  }

  return (
    <div className="flex flex-wrap gap-2">
      <DecimalInput
        id={inputId}
        value={currentNumber}
        disabled={disabled}
        placeholder={STRINGS.numberPlaceholder}
        describedBy={reenter ? hintId : undefined}
        onChange={number => onChange({ value: number, unit: currentUnit })}
        className={inputClass}
      />
      {isSingleUnit ? (
        <span
          aria-label={t('unitNumberInput.unitLabel', { unit: unitLabel(currentUnit, t) })}
          className="flex items-center px-2.5 py-1.5 text-sm text-neutral-500 dark:text-neutral-400 border border-neutral-300 dark:border-neutral-700 rounded-lg bg-neutral-50 dark:bg-neutral-800 select-none"
        >
          {unitLabel(currentUnit, t)}
        </span>
      ) : (
        <select
          aria-label={t('unitNumberInput.unit')}
          value={currentUnit}
          disabled={disabled}
          onChange={e => handleUnitChange(e.target.value)}
          className={cn(inputClass, 'w-auto')}
        >
          {allowedUnits.map(u => (
            <option key={u} value={u}>
              {unitLabel(u, t)}
            </option>
          ))}
        </select>
      )}
      {reenter && (
        <p id={hintId} role="status" className="w-full text-xs text-amber-700 dark:text-amber-300">
          {t('unitNumberInput.reenter', { unit: unitLabel(currentUnit, t) })}
        </p>
      )}
    </div>
  )
}
