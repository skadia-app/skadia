import type { ValueCheckJobCounts } from '@/api/valueCheck'

/** One line of a value re-check's counts. */
export interface ValueCheckCountLine {
  /** i18n key under `valueCheck.run.count`. */
  key: 'changed' | 'deviceRule' | 'auto' | 'removals' | 'newHints' | 'hints'
  count: number
  /** A "davon" line: part of the `changed` total. */
  indent: boolean
  /** Information only (a state after the run, not a change). */
  muted: boolean
}

/**
 * The non-zero count lines of a value re-check in display order: the total of
 * activities whose totals change, its parts by device rule and automatic
 * correction, then resets, new hints, and the hint state as information.
 */
export function valueCheckCountLines(counts: ValueCheckJobCounts): ValueCheckCountLine[] {
  const a = counts.activities
  const lines: ValueCheckCountLine[] = [
    { key: 'changed', count: counts.changed, indent: false, muted: false },
    { key: 'deviceRule', count: a.device_rule, indent: true, muted: false },
    { key: 'auto', count: a.auto, indent: true, muted: false },
    { key: 'removals', count: a.removals, indent: false, muted: false },
    { key: 'newHints', count: a.new_hints, indent: false, muted: false },
    { key: 'hints', count: a.hints, indent: false, muted: true },
  ]
  return lines.filter(l => l.count > 0)
}

/**
 * Whether the real run would change anything: offered only on the delta
 * counts. `hints` is a state (hints already shown stay counted) and would
 * offer a run on every account with open hints.
 */
export function canStartValueCheck(counts: ValueCheckJobCounts | null | undefined): boolean {
  if (!counts) return false
  const a = counts.activities
  return counts.changed > 0 || a.device_rule > 0 || a.auto > 0 || a.removals > 0 || a.new_hints > 0
}
