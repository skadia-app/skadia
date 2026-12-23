import { type ReactNode, useId } from 'react'
import SearchableEnumInput, { type DisplayOptionValue } from '@/components/gear/inputs/SearchableEnumInput'

/** A searchable choice of catalog types or fields. An entry that no longer exists leaves the choice empty. */
export function Picker({
  label,
  value,
  options,
  empty,
  onChange,
}: {
  label: ReactNode
  value: string
  options: DisplayOptionValue[]
  /** Names the choice of nothing, such as inheriting; without it a choice is needed. */
  empty?: string
  onChange: (key: string) => void
}) {
  const id = useId()
  const all = empty === undefined ? options : [{ key: '', labelDe: empty, displayLabel: empty }, ...options]
  return (
    <div className="min-w-0 space-y-1 text-sm">
      <label className="block font-medium" htmlFor={id}>
        {label}
      </label>
      <SearchableEnumInput
        id={id}
        value={all.some(option => option.key === value) ? value : ''}
        options={all}
        onChange={onChange}
        compact
      />
    </div>
  )
}
