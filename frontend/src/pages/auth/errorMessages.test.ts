import { describe, expect, it, beforeEach } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { getAuthErrorMessage } from './errorMessages'

describe('getAuthErrorMessage', () => {
  beforeEach(() => i18n.changeLanguage('de'))

  it('localizes known auth error codes', () => {
    expect(getAuthErrorMessage('missing_token')).toBe(i18n.t('auth.errors.missing_token'))
  })

  it('does not expose unknown backend auth error codes', () => {
    expect(getAuthErrorMessage('backend_added_new_error')).toBe(i18n.t('auth.errors.unknown_error'))
  })
})

describe('getAuthErrorMessage for codes the backend returns on public flows', () => {
  beforeEach(() => i18n.changeLanguage('en'))

  it.each([
    ['invalid_locale', 'The selected language is not supported.'],
    ['admin_already_created', 'The first account has already been created. Please sign in.'],
    ['email_change_expired', 'The confirmation link has expired.'],
    ['email, username, and password required', 'Email, username and password are required.'],
    ['invalid or expired token', 'Invalid or expired link.'],
    ['token required', 'Invalid or missing token.'],
    ['invalid or expired code', 'Sign-in failed. Please try again.'],
    ['missing_code', 'Sign-in failed. Please try again.'],
    ['profile_failed', 'Social login failed. Please try again.'],
    ['unknown_provider', 'Social login failed. Please try again.'],
  ])('localizes %s', (code, message) => {
    expect(getAuthErrorMessage(code)).toBe(message)
  })
})
