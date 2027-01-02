import { DANGER_LEVELS, LEVEL_COLORS, LEVEL_OPACITY } from '@/lib/avalancheReports'

/** A colour as it looks on the map, over the ground colour of a light one. */
const onMap = (color: string) => `color-mix(in srgb, ${color} ${LEVEL_OPACITY * 100}%, #f2efe9)`
const CHECKERED = `repeating-conic-gradient(${onMap('#000')} 0% 25%, ${onMap('#f00')} 0% 50%) 0 0 / 8px 8px`

/** The colour and number of an avalanche danger level, as on the map. */
export function DangerLevel({ level, text = String(level) }: { level: number; text?: string }) {
  const highest = level === DANGER_LEVELS.length
  return (
    <span
      className="inline-flex h-5 min-w-5 shrink-0 items-center justify-center rounded border border-neutral-500 px-0.5 font-semibold text-neutral-900 tabular-nums"
      style={{ background: highest ? CHECKERED : onMap(LEVEL_COLORS[level - 1]) }}
    >
      {highest ? <span className="rounded-sm bg-white px-0.5 leading-none">{text}</span> : text}
    </span>
  )
}
