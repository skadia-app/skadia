import { luminance } from './cssColor'

export const tagColorPalette = [
  { color: '#f97316', labelKey: 'orange' },
  { color: '#3b82f6', labelKey: 'blue' },
  { color: '#10b981', labelKey: 'green' },
  { color: '#8b5cf6', labelKey: 'purple' },
  { color: '#f43f5e', labelKey: 'pink' },
  { color: '#06b6d4', labelKey: 'cyan' },
  { color: '#eab308', labelKey: 'yellow' },
  { color: '#6b7280', labelKey: 'gray' },
]

/**
 * Returns '#000000' or '#ffffff' for a tag background color.
 * Threshold 0.3 (above WCAG crossover ~0.179) so that saturated mid-tones
 * like vivid green or red get white text, which looks better visually.
 */
export function getTagTextColor(hex: string): '#000000' | '#ffffff' {
  return luminance(hex) > 0.3 ? '#000000' : '#ffffff'
}

/**
 * Full style object for a tag badge: background, text color, and a subtle
 * inset border that makes very light tags visible against white backgrounds.
 */
export function getTagBadgeStyle(hex: string): { backgroundColor: string; color: string; boxShadow: string } {
  return {
    backgroundColor: hex,
    color: getTagTextColor(hex),
    boxShadow: 'inset 0 0 0 1px rgba(0,0,0,0.12)',
  }
}

export interface ResolvableTag {
  id?: string
  name: string
  is_system?: boolean
  system_code?: string | null
}

/** Excludes orphan rows that have a missing or empty `id`. */
export function selectableTags<T extends { id?: string }>(tags: readonly T[] | undefined): T[] {
  return (tags ?? []).filter(tag => Boolean(tag.id))
}

/**
 * Resolves a legacy string tag name against selectable tags:
 * exact-case trimmed match first (if unique), then an unambiguous case-folded fallback.
 */
export function resolveTagByName<T extends ResolvableTag>(
  tags: readonly T[] | undefined,
  rawName: string,
): T | undefined {
  const name = rawName.trim()
  if (!name) return undefined
  const pool = selectableTags(tags)
  const exact = pool.filter(tag => tag.name.trim() === name)
  if (exact.length === 1) return exact[0]
  if (exact.length > 1) return undefined
  const lower = name.toLowerCase()
  const folded = pool.filter(tag => tag.name.trim().toLowerCase() === lower)
  return folded.length === 1 ? folded[0] : undefined
}

/** Resolves by explicit UUID first, falling back to `resolveTagByName` only when no ID is given. */
export function resolveTagByIdOrName<T extends ResolvableTag>(
  tags: readonly T[] | undefined,
  tagId: string | undefined,
  name: string,
): T | undefined {
  const pool = selectableTags(tags)
  if (tagId) {
    return pool.find(tag => tag.id === tagId)
  }
  return resolveTagByName(pool, name)
}

/** Identifies system modifier tags strictly via `is_system === true && Boolean(system_code)`. */
export function isSystemModifierTag(tag: { is_system?: boolean; system_code?: string | null } | undefined): boolean {
  return Boolean(tag && tag.is_system === true && tag.system_code)
}

/** The activity list filtered by one tag. */
export function activitiesWithTagPath(tagId: string): string {
  return `/activities?${new URLSearchParams({ include_tags: tagId })}`
}
