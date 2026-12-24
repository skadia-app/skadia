function luminance(hex: string): number {
  const toLinear = (c: number) => {
    const s = c / 255
    return s <= 0.04045 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4)
  }
  const r = parseInt(hex.slice(1, 3), 16)
  const g = parseInt(hex.slice(3, 5), 16)
  const b = parseInt(hex.slice(5, 7), 16)
  if (isNaN(r) || isNaN(g) || isNaN(b)) return 1
  return 0.2126 * toLinear(r) + 0.7152 * toLinear(g) + 0.0722 * toLinear(b)
}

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
