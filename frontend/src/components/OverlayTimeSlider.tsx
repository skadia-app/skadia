import { useTranslation } from 'react-i18next'
import { Pause, Play } from 'lucide-react'
import { endFormatter, neighbours, type TimeStep } from '@/lib/wmsTime'

interface OverlayTimeSliderProps {
  /** Of the overlay. */
  name: string
  /** The oldest first, at least two. */
  times: TimeStep[]
  /** Null for the current state. */
  time: TimeStep | null
  current?: TimeStep
  onChange: (time: TimeStep) => void
  onCurrent: () => void
  playing: boolean
  onPlay: () => void
  onPause: () => void
  format: (step: TimeStep) => string
}

/** Moves and plays through the times next to the one shown. */
export default function OverlayTimeSlider({
  name,
  times,
  time,
  current,
  onChange,
  onCurrent,
  playing,
  onPlay,
  onPause,
  format,
}: OverlayTimeSliderProps) {
  const { t, i18n } = useTranslation()
  // A list can already contain newer observations than the one still on the map.
  const { value } = time ?? neighbours([...times].reverse(), null, current?.at ?? Date.now()).earlier ?? times[0]
  const position = times.findIndex(step => step.value === value)
  const [first, last] = [times[0], times[times.length - 1]]
  const formatEnd = endFormatter(i18n.language, first, last)
  const Icon = playing ? Pause : Play
  return (
    <div className="mt-1.5 flex items-start gap-1">
      <button
        type="button"
        onClick={playing ? onPause : onPlay}
        aria-label={t(playing ? 'map.layers.time.pause' : 'map.layers.time.play', { name })}
        className="shrink-0 rounded p-1 text-accent-DEFAULT hover:bg-neutral-200/70 dark:hover:bg-neutral-700/60 cursor-pointer"
      >
        <Icon className="h-4 w-4" aria-hidden="true" />
      </button>
      <div className="min-w-0 flex-1 pr-1">
        <input
          type="range"
          min={0}
          max={times.length - 1}
          step={1}
          value={position}
          onChange={e => onChange(times[Number(e.target.value)])}
          aria-label={t('map.layers.time.slider', { name })}
          aria-valuetext={time ? format(time) : current ? format(current) : t('map.layers.time.current')}
          className="block h-6 w-full accent-accent-DEFAULT cursor-pointer"
        />
        <div className="flex justify-between gap-2 text-[10px] tabular-nums text-neutral-500 dark:text-neutral-400">
          <span>{formatEnd(first)}</span>
          {/* It stays while it has nothing to do, so that the keyboard does not lose its place. */}
          <button
            type="button"
            onClick={() => time && onCurrent()}
            aria-disabled={!time}
            aria-label={t('map.layers.time.showCurrent', { name })}
            className="-my-1 min-h-6 px-2 text-xs leading-none text-accent-DEFAULT hover:underline cursor-pointer aria-disabled:opacity-40 aria-disabled:no-underline aria-disabled:cursor-default"
          >
            {t('map.layers.time.current')}
          </button>
          <span>{formatEnd(last)}</span>
        </div>
      </div>
    </div>
  )
}
