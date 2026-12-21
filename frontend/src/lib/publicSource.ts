// Build and browser share this check. Only the publisher can attest public
// access and the exact revision. Do not resolve host names or probe links.
const localSuffixes = new Set([
  'localhost',
  'local',
  'internal',
  'lan',
  'home',
  'corp',
  'intranet',
  'test',
  'invalid',
  'example',
  'onion',
  'arpa',
])

export function publicSource(value: unknown): string | undefined {
  if (typeof value !== 'string' || /[\s?#\\]/.test(value)) return
  const authority = /^https:\/\/([^/]+)/i.exec(value)?.[1]
  if (!authority || authority.includes('@')) return
  try {
    const url = new URL(value)
    const host = url.hostname.replace(/\.$/, '')
    const labels = host.split('.')
    // Require a public DNS name. URL normalizes alternative forms of IP literals.
    const suffix = labels.at(-1)
    if (!suffix || labels.length < 2 || host.length > 253 || localSuffixes.has(suffix) || /^\d+$/.test(suffix)) return
    if (!labels.every(label => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label))) return
    if (url.protocol === 'https:' && !url.username && !url.password) return value
  } catch {
    return
  }
}

export function validRelease(source?: string, commit?: string, release?: string) {
  if (
    !release ||
    !/^[\w][\w.+-]{0,99}$/.test(release) ||
    !commit ||
    !/^[0-9a-f]{40}$/i.test(commit) ||
    !source ||
    !publicSource(source)
  )
    return false
  const pathname = new URL(source).pathname
  const revision = pathname.match(/\/(?:tree|commit|blob)\/([^/]+)/)?.[1]
  if (revision && revision !== commit) return false
  // The publisher attests access. For a release, the path must also
  // identify the exact revision instead of a moving branch or landing page.
  return (
    pathname.split('/').some(part => part.replace(/\.(?:tar\.gz|zip)$/i, '') === commit) &&
    !pathname.includes('/refs/heads/')
  )
}
