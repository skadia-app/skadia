/**
 * What `onChange` reports for a text that is not a number, such as "1e" or a
 * single minus sign. The browser itself reports such a text as empty, which
 * would silently clear the value.
 */
export const NOT_A_NUMBER = 'NaN'

interface NumberFieldProps {
  id: string
  label: string
  value: string
  min: number
  max: number
  step?: number | 'any'
  invalid?: boolean
  /** Id of the element that explains the field. */
  describedBy?: string
  onChange: (value: string) => void
}

/** Labelled number input whose value is the entered text, empty for none. */
export function NumberField({
  id,
  label,
  value,
  min,
  max,
  step = 1,
  invalid = false,
  describedBy,
  onChange,
}: NumberFieldProps) {
  return (
    <div className="flex-1 space-y-1">
      <label htmlFor={id} className="block text-sm font-medium text-neutral-700 dark:text-neutral-300">
        {label}
      </label>
      <input
        id={id}
        type="number"
        min={min}
        max={max}
        step={step}
        // An empty value leaves the text the user is typing alone.
        value={value === NOT_A_NUMBER ? '' : value}
        // Not onChange: React leaves that out when the reported value stays the
        // same, as it does between an unfinished number and an empty field.
        onInput={e => onChange(e.currentTarget.validity.badInput ? NOT_A_NUMBER : e.currentTarget.value)}
        aria-invalid={invalid}
        aria-describedby={describedBy}
        className="w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
      />
    </div>
  )
}
