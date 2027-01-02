import { type ReactNode, useId } from 'react'
import Toggle from '@/components/Toggle'

interface SwitchRowProps {
  label: string
  /** Name of the switch where the label alone is ambiguous. */
  switchLabel?: string
  /** Read out with the switch. */
  description: ReactNode
  checked: boolean
  disabled?: boolean
  className?: string
  onChange: (checked: boolean) => void
}

/** A setting with its name, a description below it and a switch at the end of the row. */
export function SwitchRow({
  label,
  switchLabel = label,
  description,
  checked,
  disabled,
  className = '',
  onChange,
}: SwitchRowProps) {
  const descriptionId = useId()
  return (
    <div className={`flex items-start justify-between gap-4 ${className}`}>
      <div className="min-w-0 flex-1">
        <div className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{label}</div>
        <div id={descriptionId} className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
          {description}
        </div>
      </div>
      <Toggle
        checked={checked}
        onChange={onChange}
        disabled={disabled}
        aria-label={switchLabel}
        aria-describedby={descriptionId}
      />
    </div>
  )
}
