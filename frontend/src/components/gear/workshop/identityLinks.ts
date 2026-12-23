import type { WorkshopLink } from '@/api/workshop'

/** Limits shared with the server. */
export const maxLinks = 10
export const maxLinkUrl = 2048
export const maxLinkLabel = 80

/** The address as a web link, or undefined when it is no complete http or https address. */
export function webLink(url: string) {
  const text = url.trim()
  if (!text || text.length > maxLinkUrl) return undefined
  try {
    const parsed = new URL(text)
    return parsed.protocol === 'http:' || parsed.protocol === 'https:' ? parsed : undefined
  } catch {
    return undefined
  }
}

export type LinkProblem = 'url' | 'label' | 'count'

/** The first problem of a link list as entered, with the index of the link it concerns. */
export function linksProblem(links: readonly WorkshopLink[]): { problem: LinkProblem; index?: number } | undefined {
  if (links.length > maxLinks) return { problem: 'count' }
  for (const [index, link] of links.entries()) {
    if (!webLink(link.url)) return { problem: 'url', index }
    if ((link.label ?? '').trim().length > maxLinkLabel) return { problem: 'label', index }
  }
  return undefined
}

/** The links to save: trimmed, without labels that are only blanks, and without rows left entirely empty. */
export function cleanLinks(links: readonly WorkshopLink[]): WorkshopLink[] {
  return links
    .map(link => ({ url: link.url.trim(), label: link.label?.trim() || undefined }))
    .filter(link => link.url || link.label)
    .map(link => (link.label ? link : { url: link.url }))
}

/** What a link shows: its label, else the address without the scheme. */
export function linkText(link: WorkshopLink) {
  const label = link.label?.trim()
  if (label) return label
  const parsed = webLink(link.url)
  if (!parsed) return link.url
  return `${parsed.host}${parsed.pathname === '/' ? '' : parsed.pathname}${parsed.search}`
}
