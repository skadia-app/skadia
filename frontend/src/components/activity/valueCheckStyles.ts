import type { ValueReviewTone } from '@/lib/valueReview'

/**
 * Class strings of the shared UI building blocks (`frontend/AGENTS.md`,
 * "UI building blocks") for the value check surfaces. They follow the
 * user-selectable accent; red stays reserved for destructive actions.
 */

/** Filled accent button, small. One per metric group, notice or card. The transparent
 * border keeps it as tall as the outline button next to it. */
export const primaryButtonXs =
  'cursor-pointer px-3 py-1.5 rounded-lg border border-transparent text-xs font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors'

/** Neutral outline button, small. */
export const secondaryButtonXs =
  'cursor-pointer px-3 py-1.5 rounded-lg text-xs font-medium border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors'

/** Text link styled action, small. */
export const linkButtonXs =
  'cursor-pointer text-xs font-medium text-accent-DEFAULT hover:underline disabled:opacity-50 disabled:cursor-not-allowed disabled:no-underline'

/**
 * Filled accent button of a value check dialog. Pressed buttons are
 * aria-disabled, not disabled, while their request runs: a disabled button
 * would drop the keyboard focus out of the dialog.
 */
export const dialogPrimaryButton =
  'cursor-pointer flex items-center gap-2 rounded-lg px-4 py-2 text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 aria-disabled:opacity-50 aria-disabled:cursor-not-allowed transition-colors'

export type NoticeTone = 'neutral' | 'warning' | 'error'

/** Notice frame per state: amber for hints and warnings, red for failures, neutral otherwise. */
export const noticeFrame: Record<NoticeTone, string> = {
  neutral: 'rounded-lg border border-neutral-200 bg-neutral-50 dark:border-neutral-700 dark:bg-neutral-800/50',
  warning: 'rounded-lg border border-amber-200 bg-amber-50 dark:border-amber-800 dark:bg-amber-950/30',
  error: 'rounded-lg border border-red-200 bg-red-50 dark:border-red-800 dark:bg-red-950/30',
}

/**
 * Marker dot at a summary metric, per review tone (`lib/valueReview.ts`);
 * running states use a spinner. A done correction is a ring, open items are
 * filled: the shape tells them apart where the accent is close to amber
 * (the default orange) and without colour vision. Amber is the 600 shade:
 * 500 stays below the 3:1 non-text contrast on white; 600 meets it on white
 * and on the dark cards.
 */
export const reviewDot: Record<Exclude<ValueReviewTone, 'running'>, string> = {
  correction: 'border-[1.5px] border-accent-DEFAULT',
  warning: 'bg-amber-600',
  error: 'bg-red-500',
}

/** Icon colour of a review state line, per review tone; same colours as the marker dot. */
export const reviewIcon: Record<ValueReviewTone, string> = {
  running: 'text-accent-DEFAULT',
  correction: 'text-accent-DEFAULT',
  warning: 'text-amber-600',
  error: 'text-red-500',
}
