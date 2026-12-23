import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { mutedClass } from '../controls'
import type { CostState } from '@/api/workshop'

export type PriceState = Exclude<CostState, 'ambiguous'>

const states: readonly PriceState[] = ['booked', 'included', 'unknownPrice']

/** One question for what something cost; "none" is offered where recording a cost is optional. */
export function PriceChoice({
  value,
  onChange,
  optional,
  disabled,
}: {
  value: PriceState | 'none'
  onChange: (value: PriceState | 'none') => void
  optional?: boolean
  disabled?: boolean
}) {
  const { t } = useTranslation()
  const name = useId()
  const choices = optional ? (['none', ...states] as const) : states
  return (
    <fieldset className="space-y-1.5" disabled={disabled}>
      <legend className="mb-1 text-sm font-medium">{t('workshop.costs.price.question')}</legend>
      {choices.map(choice => (
        <label key={choice} className="flex cursor-pointer items-start gap-2 text-sm">
          <input
            type="radio"
            name={name}
            className="mt-0.5 accent-accent-DEFAULT"
            checked={value === choice}
            aria-describedby={value === choice && choice !== 'booked' ? `${name}-help` : undefined}
            onChange={() => onChange(choice)}
          />
          <span>
            {t(`workshop.costs.price.${choice}`)}
            {/* Only the chosen answer explains itself, so the question stays short. */}
            {value === choice && choice !== 'booked' && (
              <span id={`${name}-help`} className={`block ${mutedClass}`}>
                {t(`workshop.costs.price.${choice}Help`)}
              </span>
            )}
          </span>
        </label>
      ))}
    </fieldset>
  )
}
