import { dateFormat } from '@/lib/format'
import { useId, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronDown, ChevronLeft, ChevronRight, Clock } from 'lucide-react'
import { type OverlayTimeState, useTimeChoice } from '@/hooks/useTimeChoice'
import { displayMapLayerName } from '@/lib/i18nDisplay'
import { isForecastOf, shippedOverlayNote } from '@/lib/shippedOverlays'
import { neighbours, type TimeStep, timeFormatter } from '@/lib/wmsTime'
import OverlayLegend from './OverlayLegend'
import OverlayTimeSlider from './OverlayTimeSlider'
import ShippedOverlayNote from './ShippedOverlayNote'
import { Spinner } from './ui/Spinner'

const STEP_CLASS =
  'shrink-0 rounded p-1 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-200/70 dark:hover:bg-neutral-700/60 cursor-pointer aria-disabled:opacity-40 aria-disabled:cursor-not-allowed'

interface TimeSelectProps {
  /** Of the overlay. */
  name: string
  /** Null for the current state. */
  time: TimeStep | null
  anchor: TimeStep | null
  onChange: (time: TimeStep | null) => void
  onStep: (direction: 'earlier' | 'later') => void
  steps: TimeStep[]
  format: (step: TimeStep) => string
}

/** Lists the times of the service and steps through them. */
function TimeSelect({ name, time, anchor, onChange, onStep, steps, format }: TimeSelectProps) {
  const { t } = useTranslation()
  // Formatting up to a thousand times takes a moment.
  const options = useMemo(
    () =>
      steps.map(step => (
        <option key={step.value} value={step.value}>
          {format(step)}
        </option>
      )),
    [steps, format],
  )
  const near = neighbours(steps, anchor, Date.now())

  return (
    <div className="flex items-center gap-1">
      <button
        type="button"
        onClick={() => onStep('earlier')}
        aria-disabled={!near.earlier}
        aria-label={t('map.layers.time.earlier', { name })}
        className={STEP_CLASS}
      >
        <ChevronLeft className="h-4 w-4" aria-hidden="true" />
      </button>
      <select
        aria-label={t('map.layers.time.label', { name })}
        value={time?.value ?? ''}
        onChange={e => onChange(steps.find(({ value }) => value === e.target.value) ?? null)}
        className="min-w-0 flex-1 rounded border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 px-1 py-0.5 text-neutral-700 dark:text-neutral-200"
      >
        <option value="">{t('map.layers.time.current')}</option>
        {options}
      </select>
      <button
        type="button"
        onClick={() => onStep('later')}
        aria-disabled={!near.later}
        aria-label={t('map.layers.time.later', { name })}
        className={STEP_CLASS}
      >
        <ChevronRight className="h-4 w-4" aria-hidden="true" />
      </button>
    </div>
  )
}

interface TimeStatusProps {
  radar: boolean
  choice: ReturnType<typeof useTimeChoice>
  open: boolean
  /** The images of the chosen time take long. */
  slow: boolean
  /** When the current state was loaded, if that is long ago. */
  outdated: number | undefined
  ageMinutes?: number
  /** Some images could not be loaded. */
  incomplete: boolean
  /** The overlay does not cover the middle of the map. */
  uncovered: boolean
  /** The chosen time lies ahead, and the overlay shows measurements otherwise. */
  forecast: boolean
  format: (step: TimeStep) => string
}

/** Says what is loading and what the map or the list of times lacks. */
function TimeStatus({
  choice,
  radar,
  open,
  slow,
  outdated,
  ageMinutes,
  incomplete,
  uncovered,
  forecast,
  format,
}: TimeStatusProps) {
  const { t } = useTranslation()
  const { service, playing } = choice
  const problems = [
    open && service.isError && t('map.layers.time.unreachable'),
    open && service.data?.times.length === 0 && t('map.layers.time.none'),
  ]
  // The map still shows another time while it is loading.
  if (!slow) {
    problems.push(
      choice.check === 'no_data' && t(radar ? 'map.layers.radar.deleted' : 'map.layers.time.noData'),
      choice.check === 'failed' && t('map.layers.time.failed'),
      // The two above say the same more precisely, and the check may still be running.
      incomplete &&
        (choice.named === null || choice.check === 'shown' || choice.check === 'unknown') &&
        t('map.layers.time.incomplete'),
    )
  }
  if (uncovered) problems.push(t('map.layers.time.uncovered'))
  if (choice.current && ageMinutes !== undefined) {
    problems.push(t('map.layers.time.staleImage', { time: format(choice.current) }))
  } else if (outdated !== undefined) {
    const loadedAt = format({ value: '', at: outdated - (outdated % 60_000), precision: 'time' })
    problems.push(t('map.layers.time.outdated', { time: loadedAt }))
  }
  return (
    <div role="status" className="px-2.5 text-[11px] [&>p]:pb-1.5">
      {forecast && <p>{t('map.layers.time.forecast')}</p>}
      {choice.loading && <p>{t('map.layers.time.loading')}</p>}
      {slow && !playing && <p>{t('map.layers.time.drawing')}</p>}
      {problems
        .filter(text => text !== false)
        .map(text => (
          <p key={text} className="text-amber-700 dark:text-amber-300">
            {text}
          </p>
        ))}
    </div>
  )
}

interface OverlayTimeProps
  extends OverlayTimeState,
    Pick<TimeStatusProps, 'open' | 'slow' | 'outdated' | 'ageMinutes' | 'uncovered'> {
  onToggle: () => void
}

/**
 * On the main map for an overlay with times: the one it shows, whether it has
 * data for it and, unfolded, the choice. The layer list would cover the map on
 * a phone while the user looks for a time.
 */
export default function OverlayTime({
  open,
  onToggle,
  slow,
  outdated,
  ageMinutes,
  uncovered,
  ...state
}: OverlayTimeProps) {
  const { t, i18n } = useTranslation()
  const { layer } = state
  const radar = layer.source_kind === 'radar_composite'
  const name = displayMapLayerName(layer, t)
  const note = shippedOverlayNote(layer)
  const contentId = useId()
  const format = useMemo(() => timeFormatter(i18n.language), [i18n.language])
  const currentLabel =
    state.current &&
    (radar
      ? dateFormat({ hour: '2-digit', minute: '2-digit' }, undefined, i18n.language).format(state.current.at)
      : format(state.current))
  const choice = useTimeChoice(state, open)
  const { service, section, steps, named, playing } = choice
  return (
    <div
      className={`pointer-events-auto max-w-full rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm shadow-md text-xs text-neutral-600 dark:text-neutral-300 ${open ? 'w-80' : ''}`}
    >
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={open}
        aria-controls={contentId}
        className="flex w-full items-center gap-1.5 px-2.5 py-1 font-medium rounded-lg hover:bg-neutral-100 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
      >
        {playing && slow ? (
          <Spinner className="h-3.5 w-3.5 shrink-0" />
        ) : (
          <Clock className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
        )}
        <span className="min-w-0 truncate">{name}</span>{' '}
        <span className="shrink-0 tabular-nums text-neutral-900 dark:text-neutral-100">
          {named ? format(named) : t('map.layers.time.current')}
          {!named && currentLabel && ` ${currentLabel}`}
        </span>
        <ChevronDown
          className={`ml-auto h-3.5 w-3.5 shrink-0 transition-transform ${open ? '' : 'rotate-180'}`}
          aria-hidden="true"
        />
      </button>
      <div id={contentId} hidden={!open} className="px-1.5 pb-1.5">
        {open && (
          <>
            <TimeSelect
              name={name}
              time={named}
              anchor={choice.anchor}
              onChange={choice.choose}
              onStep={choice.step}
              steps={steps}
              format={format}
            />
            {section.length > 1 && (
              <OverlayTimeSlider
                name={name}
                times={section}
                time={named}
                current={state.current}
                onChange={choice.slide}
                onCurrent={() => choice.choose(null)}
                playing={playing}
                onPlay={choice.play}
                onPause={choice.stop}
                format={format}
              />
            )}
            <div className={radar ? 'max-h-[min(20rem,36dvh)] overflow-auto' : undefined}>
              {(radar || (service.data?.legends.length ?? 0) > 0) && (
                <div className="mt-1 px-1">
                  <OverlayLegend layer={layer} />
                </div>
              )}
              {note && (
                <div className="mt-1 px-1 text-[11px]">
                  <ShippedOverlayNote text={note} />
                </div>
              )}
            </div>
          </>
        )}
      </div>
      <TimeStatus
        radar={radar}
        choice={choice}
        open={open}
        slow={slow}
        outdated={outdated}
        ageMinutes={ageMinutes}
        incomplete={state.incomplete}
        uncovered={uncovered}
        forecast={named !== null && isForecastOf(layer, named.at)}
        format={format}
      />
    </div>
  )
}
