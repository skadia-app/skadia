import type { ButtonHTMLAttributes } from 'react'
import { cn } from '@/lib/utils'
import { yearColor, yearLineType } from './yearColor'

interface YearButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  year: number
  currentYear: number
  active: boolean
}

/**
 * Selects a year in a chart that compares years. It shows the color of the year
 * and, once the colors repeat, its line.
 */
export function YearButton({ year, currentYear, active, className, ...button }: YearButtonProps) {
  const color = yearColor(year)
  const line = yearLineType(year, currentYear)
  return (
    <button
      type="button"
      aria-pressed={active}
      {...button}
      className={cn(
        'inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-xs font-medium border cursor-pointer transition-all',
        active
          ? 'border-transparent text-neutral-950'
          : 'border-neutral-200 dark:border-neutral-700 text-neutral-500 dark:text-neutral-400 bg-transparent',
        className,
      )}
      style={active ? { backgroundColor: color } : {}}
    >
      {line !== 'solid' ? (
        <span
          aria-hidden="true"
          className="w-4 inline-block border-t-2"
          style={{ borderTopStyle: line, borderTopColor: active ? 'currentColor' : color }}
        />
      ) : (
        !active && <span className="w-2 h-2 rounded-full inline-block" style={{ backgroundColor: color }} />
      )}
      {year}
    </button>
  )
}
