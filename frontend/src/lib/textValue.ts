// The text of a value that comes from outside; empty for anything else.
export function textValue(value: unknown): string {
  return typeof value === 'string' && value.trim() ? value : ''
}
