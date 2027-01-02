import { cn } from '@/lib/utils'

export type Tone = 'bad' | 'medium' | 'good'

const STROKE: Record<Tone, string> = {
  bad: 'stroke-red-600 dark:stroke-red-400',
  medium: 'stroke-yellow-500 dark:stroke-amber-400',
  good: 'stroke-green-600 dark:stroke-green-400',
}

const CENTER = 100
const RADIUS = 86
const START = -210
const SWEEP = 240
const GAP = 2.6

function at(degrees: number, radius = RADIUS): string {
  const angle = (degrees * Math.PI) / 180
  return `${(CENTER + radius * Math.cos(angle)).toFixed(2)} ${(CENTER + radius * Math.sin(angle)).toFixed(2)}`
}

/**
 * A value on an arc of levels. Only the present level has a colour, and its name
 * is written below the value. `position` is the place within that level, 0 to 1.
 */
export function Gauge({
  levels,
  present,
  position,
  value,
  unit,
  word,
}: {
  /** The share of the arc and the colour of each level. */
  levels: readonly { share: number; tone: Tone }[]
  present: number
  position: number
  value: string
  unit?: string
  word: string
}) {
  const total = levels.reduce((sum, { share }) => sum + share, 0)
  let from = START
  const arcs = levels.map(({ share, tone }) => {
    const to = from + (share / total) * SWEEP
    const arc = { from, to, tone }
    from = to
    return arc
  })
  const { from: low, to: high } = arcs[present]
  const mark = low + Math.min(1, Math.max(0, position)) * (high - low)

  return (
    <svg viewBox="0 2 200 148" fill="none" className="block h-full max-h-[148px] w-full max-w-[200px]">
      {arcs.map(({ from, to, tone }, i) => {
        const a = from + (i > 0 ? GAP : 0)
        const b = to - (i < arcs.length - 1 ? GAP : 0)
        return (
          <path
            key={from}
            d={`M${at(a)}A${RADIUS} ${RADIUS} 0 ${b - a > 180 ? 1 : 0} 1 ${at(b)}`}
            strokeWidth={13}
            className={i === present ? STROKE[tone] : 'stroke-neutral-200 dark:stroke-neutral-800'}
          />
        )
      })}
      <path
        d={`M${at(mark, 75)}L${at(mark, 97)}`}
        strokeWidth={11}
        strokeLinecap="round"
        className="stroke-white dark:stroke-neutral-950"
      />
      <path
        d={`M${at(mark, 76)}L${at(mark, 96)}`}
        strokeWidth={5}
        strokeLinecap="round"
        className="stroke-neutral-900 dark:stroke-neutral-100"
      />
      <text
        x={CENTER}
        y={96}
        textAnchor="middle"
        className="fill-neutral-900 text-[44px] font-semibold tracking-tight tabular-nums dark:fill-neutral-100"
      >
        {value}
        {unit && (
          <tspan dx={4} className="fill-neutral-600 text-[17px] font-medium tracking-normal dark:fill-neutral-400">
            {unit}
          </tspan>
        )}
      </text>
      <text
        x={CENTER}
        y={124}
        textAnchor="middle"
        className={cn(
          'fill-neutral-900 font-semibold dark:fill-neutral-100',
          word.length > 14 ? 'text-[13px]' : 'text-[16px]',
        )}
      >
        {word}
      </text>
    </svg>
  )
}
