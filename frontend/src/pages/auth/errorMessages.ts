import { i18n } from '@/i18n/i18n'

/**
 * Codes the auth endpoints return as free text instead of a snake_case code,
 * mapped to the catalog key that describes them.
 */
const LEGACY_ERROR_CODES: Record<string, string> = {
  'email, username, and password required': 'registration_fields_required',
  'invalid or expired token': 'invalid_or_expired_token',
  'token required': 'missing_token',
  'code required': 'exchange_failed',
  'invalid or expired code': 'exchange_failed',
  'provider not configured': 'provider_error',
  'unknown provider': 'provider_error',
  // Redirect codes of the social login callback.
  missing_code: 'exchange_failed',
  profile_failed: 'provider_error',
  unknown_provider: 'provider_error',
}

/** Auth error code -> user-facing message lookup, with the waiting time where the server names one. */
export function getAuthErrorMessage(code: string, retryAfterS?: number): string {
  if (code === 'too_many_requests' && retryAfterS && retryAfterS > 0)
    return i18n.t('auth.errors.too_many_requests_retry', { minutes: Math.ceil(retryAfterS / 60) })
  const key = `auth.errors.${LEGACY_ERROR_CODES[code] ?? code}`
  return i18n.exists(key) ? i18n.t(key) : i18n.t('auth.errors.unknown_error')
}
