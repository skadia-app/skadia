import { isRecord } from '@/lib/isRecord'

/**
 * Whether a field holds nothing: no text, no number behind a unit, no entry of a list and no sub-field with a value.
 * A form that sends its fields leaves such a field out, which removes the value recorded for it.
 */
export function isEmptyValue(value: unknown): boolean {
  if (value == null || value === '') return true
  if (Array.isArray(value)) return !value.length
  if (!isRecord(value)) return false
  // A number with its unit; the form keeps the unit while the number is cleared.
  return 'value' in value ? isEmptyValue(value.value) : Object.values(value).every(isEmptyValue)
}

/** The fields that hold a value, down to the sub-fields. */
export function withoutEmptyValues(fields: Readonly<Record<string, unknown>>): Record<string, unknown> {
  return Object.fromEntries(
    Object.entries(fields).flatMap(([key, value]) =>
      isEmptyValue(value) ? [] : [[key, isRecord(value) && !('value' in value) ? withoutEmptyValues(value) : value]],
    ),
  )
}
