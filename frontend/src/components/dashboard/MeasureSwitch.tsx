import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'
import { useMeasureText, type Measure, type Sums } from './measures'

/** The sums, which are at the same time the switch for what is shown. */
export function MeasureSwitch({
  label,
  measures,
  chosen,
  onChoose,
  sums,
  large = false,
  detail,
}: {
  label: string
  measures: readonly Measure[]
  chosen: Measure
  onChoose: (measure: Measure) => void
  sums: Sums
  large?: boolean
  detail?: (measure: Measure) => string | undefined
}) {
  const { t } = useTranslation()
  const text = useMeasureText()
  const shown = (measure: Measure) => (
    <>
      <span
        className={cn(
          'block font-semibold text-neutral-900 dark:text-neutral-100',
          large ? 'text-[22px]/8' : 'text-base/5',
        )}
      >
        {(large ? text.total : text.value)(measure, sums[measure])}
      </span>
      <span className="block">{text.label(measure, sums.deducted[measure])}</span>
      {detail?.(measure) && <span className="block">{detail(measure)}</span>}
    </>
  )
  const box =
    'min-w-0 px-2.5 py-1.5 text-left text-[13px]/5 wrap-anywhere tabular-nums text-neutral-600 dark:text-neutral-400'

  // Nothing to choose from.
  if (measures.length === 1) return <div className={cn(box, '-ml-2.5')}>{shown(measures[0])}</div>
  return (
    <div
      role="group"
      aria-label={t('dashboardPage.measureSwitch', { section: label })}
      className={cn('-ml-2.5 grid gap-1', large ? 'grid-cols-2 md:grid-cols-4' : 'auto-cols-fr grid-flow-col')}
    >
      {measures.map(measure => (
        <button
          key={measure}
          type="button"
          aria-pressed={measure === chosen}
          onClick={() => onChoose(measure)}
          className={cn(
            box,
            'cursor-pointer rounded-lg hover:bg-neutral-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT aria-pressed:bg-neutral-100 dark:hover:bg-neutral-900 dark:aria-pressed:bg-neutral-800',
          )}
        >
          {shown(measure)}
        </button>
      ))}
    </div>
  )
}
