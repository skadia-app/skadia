import { ApiError } from '@/api/client'

// Slider positions of the trim an edit draft holds, on the GPS points the
// editor shows (the whole recording).

export interface DraftTrimEdit {
  type: string
  timestamp?: string
  from_utc?: string
  to_utc?: string
}

export interface DraftTrimPoint {
  time: string
}

/**
 * Returns the indices of the draft's trim on points, applying trim_start,
 * trim_end and crop entries in order like the server does. A bound snaps to
 * the point it was picked from: the start to the first point at or after it,
 * the end to the last point at or before it (millisecond precision). Returns
 * null when the draft holds no trim or no point lies inside it.
 */
export function draftTrimIndices(
  edits: readonly DraftTrimEdit[],
  points: readonly DraftTrimPoint[],
): { start: number; end: number } | null {
  let from: number | null = null
  let to: number | null = null
  for (const e of edits) {
    if (e.type === 'trim_start' && e.timestamp) {
      from = Date.parse(e.timestamp)
    } else if (e.type === 'trim_end' && e.timestamp) {
      to = Date.parse(e.timestamp)
    } else if (e.type === 'crop' && e.from_utc && e.to_utc) {
      const f = Date.parse(e.from_utc)
      const t = Date.parse(e.to_utc)
      from = from === null ? f : Math.max(from, f)
      to = to === null ? t : Math.min(to, t)
    }
  }
  if (from === null && to === null) return null
  if ((from !== null && Number.isNaN(from)) || (to !== null && Number.isNaN(to))) return null

  const times = points.map(p => Date.parse(p.time))
  const start = from === null ? 0 : times.findIndex(t => t >= from)
  let end = times.length - 1
  if (to !== null) {
    end = -1
    for (let i = times.length - 1; i >= 0; i--) {
      if (times[i] <= to) {
        end = i
        break
      }
    }
  }
  if (start < 0 || end < 0 || start >= end) return null
  return { start, end }
}

/** Part of the recording an activity covers after its splits (open bounds absent). */
export interface SplitWindow {
  from?: string
  to?: string
}

/**
 * Returns the index range of points the trim sliders may use: the points
 * inside the split window, or all points without a split. The editor shows
 * the whole recording, and a trim must not reach past a split.
 */
export function splitWindowIndexBounds(
  split: SplitWindow | null | undefined,
  points: readonly DraftTrimPoint[],
): { min: number; max: number } {
  const full = { min: 0, max: Math.max(points.length - 1, 0) }
  if (!split || (!split.from && !split.to)) return full
  const times = points.map(p => Date.parse(p.time))
  const from = split.from ? Date.parse(split.from) : null
  const to = split.to ? Date.parse(split.to) : null
  const min = from === null ? 0 : times.findIndex(t => t >= from)
  let max = times.length - 1
  if (to !== null) {
    max = -1
    for (let i = times.length - 1; i >= 0; i--) {
      if (times[i] <= to) {
        max = i
        break
      }
    }
  }
  if (min < 0 || max < 0 || min > max) return full
  return { min, max }
}

/** Code of the apply error for a trim past the activity's split. */
export const TRIM_OUTSIDE_SPLIT_CODE = 'trim_outside_split'

/** Whether applying the edits failed because the trim reaches past a split. */
export function isTrimOutsideSplitError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 400 && err.json?.code === TRIM_OUTSIDE_SPLIT_CODE
}

/** Code of the apply error for an activity that kept changing while the trim ran. */
export const TRIM_STATE_CHANGED_CODE = 'trim_state_changed'

/** Whether applying the edits failed because the activity changed meanwhile; sending it again can succeed. */
export function isTrimStateChangedError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 409 && err.json?.code === TRIM_STATE_CHANGED_CODE
}
