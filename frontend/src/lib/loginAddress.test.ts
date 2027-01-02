import { expect, it } from 'vitest'
import { loginAddress } from './loginAddress'

it('leads back to the changes that wait, but drops every other fragment', () => {
  const settings = { pathname: '/settings', search: '?tab=ai' }
  expect(loginAddress({ ...settings, hash: '#agent-changes' })).toBe(
    '/login?returnTo=%2Fsettings%3Ftab%3Dai%23agent-changes',
  )
  expect(loginAddress({ ...settings, hash: '#token=secret' })).toBe('/login?returnTo=%2Fsettings%3Ftab%3Dai')
})
