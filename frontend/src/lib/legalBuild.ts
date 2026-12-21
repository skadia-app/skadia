import { publicSource, validRelease } from '@/lib/publicSource'
import { frontendBuildInfo } from '@/lib/buildInfo'

export const PROJECT_URL = 'https://github.com/skadia-app/skadia'

function meta(key: string) {
  return document.querySelector<HTMLMetaElement>(`meta[name="skadia-${key}"]`)?.content
}

function legalAsset(key: string, file: string) {
  const path = meta(key)
  if (!path) return undefined
  const match = /^\/assets\/legal\/[0-9a-f]{64}\/([^/]+)$/.exec(path)
  return match?.[1] === file ? path : undefined
}

export function buildSource() {
  return publicSource(meta('source-url'))
}

export function legalBuild() {
  const source = buildSource()
  const label = meta('release')
  const commit = meta('commit') ?? frontendBuildInfo().git_commit
  const release = validRelease(source, commit, label) ? label : undefined
  const revision = /^[0-9a-f]{7,40}$/i.test(commit) ? commit : undefined
  // Only link to a specific upstream changelog when the source identifies that very revision.
  const upstream = release && revision?.length === 40 && source === `${PROJECT_URL}/tree/${revision}`
  return {
    version: release || revision?.slice(0, 12),
    changes: `${PROJECT_URL}/blob/${upstream ? revision : 'main'}/CHANGELOG.md`,
    documentation: `${PROJECT_URL}/blob/main/README.md`,
    license: legalAsset('license-text', 'skadia-license.txt'),
    download: legalAsset('notices-text', 'third-party-notices.txt'),
    notices: legalAsset('notices-json', 'third-party-notices.json'),
  }
}
