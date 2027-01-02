/** Element of the settings page that agent programs and notifications link to. */
export const AGENT_CHANGES_ID = 'agent-changes'

/**
 * Address of the login page that leads back here. Of the fragments only the one agent programs link to is kept: any
 * other may hold something that does not belong into an address sent to the server.
 */
export function loginAddress({ pathname, search, hash }: Pick<Location, 'pathname' | 'search' | 'hash'>): string {
  const anchor = hash === `#${AGENT_CHANGES_ID}` ? hash : ''
  return `/login?returnTo=${encodeURIComponent(pathname + search + anchor)}`
}
