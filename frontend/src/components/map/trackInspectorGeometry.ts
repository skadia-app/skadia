export interface Point2D {
  x: number
  y: number
}

export interface Size2D {
  width: number
  height: number
}

export interface SafeInsets {
  top?: number
  right?: number
  bottom?: number
  left?: number
}

export interface FeatureLike {
  properties?: Record<string, unknown> | null
}

export interface ExtractedHitActivityIds {
  ids: string[]
  totalUniqueCount: number
  truncated: boolean
}

/**
 * Deduplicates rendered MVT features by `activity_id`, retaining the newest
 * `activity_date` seen per activity, sorts descending by `activity_date`, and
 * caps the returned list to `maxIds`.
 */
export function extractUniqueHitActivityIds(
  features: ReadonlyArray<FeatureLike>,
  maxIds = 500,
): ExtractedHitActivityIds {
  const newestDateById = new Map<string, string>()

  for (const feature of features) {
    const props = feature.properties
    if (!props) continue

    const rawId = props.activity_id
    if (typeof rawId !== 'string') continue
    const id = rawId.trim()
    if (!id) continue

    const rawDate = props.activity_date
    const dateStr = typeof rawDate === 'string' ? rawDate.trim() : ''

    const prevDate = newestDateById.get(id)
    if (prevDate === undefined || dateStr > prevDate) {
      newestDateById.set(id, dateStr)
    }
  }

  const entries = Array.from(newestDateById.entries())
  entries.sort((a, b) => {
    if (a[1] !== b[1]) return a[1] > b[1] ? -1 : 1
    return a[0] < b[0] ? -1 : a[0] > b[0] ? 1 : 0
  })

  const totalUniqueCount = entries.length
  const cap = Math.max(0, Math.floor(maxIds))
  const sliced = entries.slice(0, cap).map(([id]) => id)

  return {
    ids: sliced,
    totalUniqueCount,
    truncated: totalUniqueCount > cap,
  }
}

function resolveInsets(insets?: number | SafeInsets): Required<SafeInsets> {
  if (typeof insets === 'number') {
    return { top: insets, right: insets, bottom: insets, left: insets }
  }
  return {
    top: insets?.top ?? 12,
    right: insets?.right ?? 12,
    bottom: insets?.bottom ?? 12,
    left: insets?.left ?? 12,
  }
}

/**
 * Clamps a popover position cleanly inside the container bounds respecting the
 * given margin or directional safe insets.
 */
export function clampPopoverPosition(
  pos: Point2D,
  container: Size2D,
  panel: Size2D,
  margin: number | SafeInsets = 12,
): Point2D {
  const ins = resolveInsets(margin)
  const minX = ins.left
  const minY = ins.top
  const maxX = Math.max(minX, container.width - panel.width - ins.right)
  const maxY = Math.max(minY, container.height - panel.height - ins.bottom)

  return {
    x: Math.min(Math.max(pos.x, minX), maxX),
    y: Math.min(Math.max(pos.y, minY), maxY),
  }
}

/**
 * Computes the initial screen-relative position for the Track Inspector
 * popover near the click anchor while keeping it inside safe container bounds.
 */
export function computeInitialPopoverPosition(
  anchor: Point2D,
  container: Size2D,
  panel: Size2D,
  safeInsets?: SafeInsets,
): Point2D {
  const ins = resolveInsets(safeInsets)
  const offset = 12

  // Prefer opening below-right of the click point; flip if it would overflow.
  let x = anchor.x + offset
  if (x + panel.width > container.width - ins.right) {
    const leftCandidate = anchor.x - panel.width - offset
    if (leftCandidate >= ins.left) {
      x = leftCandidate
    }
  }

  let y = anchor.y + offset
  if (y + panel.height > container.height - ins.bottom) {
    const topCandidate = anchor.y - panel.height - offset
    if (topCandidate >= ins.top) {
      y = topCandidate
    }
  }

  return clampPopoverPosition({ x, y }, container, panel, ins)
}

/**
 * Chooses whether the hover preview card opens to the right or left of the
 * activity list, defaulting to `'right'` and flipping to `'left'` if right overflows.
 */
export function computePreviewSide(
  popoverLeft: number,
  popoverWidth: number,
  previewWidth: number,
  containerWidth: number,
  gap = 8,
  margin = 12,
): 'right' | 'left' {
  const rightEnd = popoverLeft + popoverWidth + gap + previewWidth
  const rightLimit = containerWidth - margin
  if (rightEnd <= rightLimit) {
    return 'right'
  }
  const leftStart = popoverLeft - gap - previewWidth
  if (leftStart >= margin) {
    return 'left'
  }
  const rightSpace = containerWidth - margin - (popoverLeft + popoverWidth + gap)
  const leftSpace = popoverLeft - gap - margin
  return leftSpace > rightSpace ? 'left' : 'right'
}

/**
 * Returns true only when pointer down and up points are within the click drag
 * threshold so map panning never triggers a track inspection click.
 */
export function isClickWithinDragThreshold(
  downPoint: Point2D | null | undefined,
  upPoint: Point2D | null | undefined,
  maxDistancePx = 5,
): boolean {
  if (!downPoint || !upPoint) return false
  const dx = upPoint.x - downPoint.x
  const dy = upPoint.y - downPoint.y
  return Math.hypot(dx, dy) <= maxDistancePx
}
