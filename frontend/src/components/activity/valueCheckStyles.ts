/**
 * Class strings of the shared UI building blocks (`frontend/AGENTS.md`,
 * "UI building blocks") for the value check surfaces. They follow the
 * user-selectable accent; red stays reserved for destructive actions.
 */

/** Filled accent button, small. One per notice entry or card. The transparent
 * border keeps it as tall as the outline button next to it. */
export const primaryButtonXs =
  'cursor-pointer px-3 py-1.5 rounded-lg border border-transparent text-xs font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors'

/** Neutral outline button, small. */
export const secondaryButtonXs =
  'cursor-pointer px-3 py-1.5 rounded-lg text-xs font-medium border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors'

/** Text link styled action, small. */
export const linkButtonXs =
  'cursor-pointer text-xs font-medium text-accent-DEFAULT hover:underline disabled:opacity-50 disabled:cursor-not-allowed disabled:no-underline'

export type NoticeTone = 'neutral' | 'warning' | 'error'

/** Notice frame per state: amber for hints and warnings, red for failures, neutral otherwise. */
export const noticeFrame: Record<NoticeTone, string> = {
  neutral: 'rounded-lg border border-neutral-200 bg-neutral-50 dark:border-neutral-700 dark:bg-neutral-800/50',
  warning: 'rounded-lg border border-amber-200 bg-amber-50 dark:border-amber-800 dark:bg-amber-950/30',
  error: 'rounded-lg border border-red-200 bg-red-50 dark:border-red-800 dark:bg-red-950/30',
}

/** Dividers between the entries of one notice, matching its frame. */
export const noticeDivider: Record<NoticeTone, string> = {
  neutral: 'divide-y divide-neutral-200 dark:divide-neutral-700',
  warning: 'divide-y divide-amber-200 dark:divide-amber-800',
  error: 'divide-y divide-red-200 dark:divide-red-800',
}
