import type { Attention } from './noticeState'

/** The colours that say how much maintenance presses, the same in every list, chip, bar and notice. */
export const careTone: Record<Attention, { chip: string; text: string; bar: string }> = {
  due: {
    chip: 'bg-rose-100 text-rose-800 dark:bg-rose-950 dark:text-rose-200',
    text: 'text-rose-700 dark:text-rose-300',
    bar: 'bg-rose-600 dark:bg-rose-400',
  },
  soon: {
    chip: 'bg-amber-100 text-amber-800 dark:bg-amber-950 dark:text-amber-200',
    text: 'text-amber-800 dark:text-amber-300',
    bar: 'bg-amber-600 dark:bg-amber-400',
  },
  clarify: {
    chip: 'bg-neutral-100 text-neutral-700 dark:bg-neutral-800 dark:text-neutral-200',
    text: 'text-neutral-600 dark:text-neutral-400',
    bar: 'bg-neutral-400',
  },
  none: {
    chip: 'bg-emerald-100 text-emerald-800 dark:bg-emerald-950 dark:text-emerald-200',
    text: 'text-emerald-800 dark:text-emerald-300',
    bar: 'bg-emerald-600 dark:bg-emerald-500',
  },
}
