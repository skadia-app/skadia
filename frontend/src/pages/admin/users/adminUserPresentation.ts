import type { TFunction } from 'i18next'
import { i18n } from '@/i18n/i18n'
import { fmtDateTime } from '@/lib/format'
import { getAuthErrorMessage } from '@/pages/auth/errorMessages'

export const fmtTs = (iso: string | null): string => (iso ? fmtDateTime(iso) : '—')

export function getAdminErrorMessage(code: string, t: TFunction): string {
  const key = `adminUsers.errors.${code}`
  if (i18n.exists(key)) return t(key)
  return getAuthErrorMessage(code)
}
