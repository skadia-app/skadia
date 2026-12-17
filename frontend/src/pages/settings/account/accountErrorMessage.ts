import { getAuthErrorMessage } from '@/pages/auth/errorMessages'

export function getAccountErrorMessage(err: unknown): string {
  const code = err instanceof Error ? err.message.trim() : ''
  return getAuthErrorMessage(code && !code.includes(' ') ? code : 'internal_error')
}
