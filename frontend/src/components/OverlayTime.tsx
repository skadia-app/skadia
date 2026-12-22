import { useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQuery } from '@tanstack/react-query'
import { ChevronDown, ChevronLeft, ChevronRight, Clock } from 'lucide-react'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { checkOverlayTime } from '@/lib/overlayTimeCheck'
import { loadTimes, neighbours, type TimeStep, timeFormatter } from '@/lib/wmsTime'

/** Asked again each time it is needed: a service adds new times and drops old ones. */
const ALWAYS_FRESH = {
  staleTime: 0,
  gcTime: 0,
  retry: false,
  refetchOnWindowFocus: false,
  // Without a network it says so at once instead of loading later.
  networkMode: 'always',
} as const

const STEP_CLASS =
  'shrink-0 rounded p-1 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-200/70 dark:hover:bg-neutral-700/60 cursor-pointer aria-disabled:opacity-40 aria-disabled:cursor-not-allowed'

interface TimeSelectProps {
  layer: MapLayer | UserMapLayer
  /** Null for the current state. */
  time: TimeStep | null
  onChange: (time: TimeStep | null) => void
  steps: TimeStep[]
  format: (step: TimeStep) => string
}

/** Lists the times of the service and steps through them. */
function TimeSelect({ layer, time, onChange, steps, format }: TimeSelectProps) {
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
  const near = neighbours(steps, time, Date.now())

  function step(direction: 'earlier' | 'later') {
    const next = neighbours(steps, time, Date.now())[direction]
    if (next) onChange(next)
  }

  return (
    <div className="flex items-center gap-1">
      <button
        type="button"
        onClick={() => step('earlier')}
        aria-disabled={!near.earlier}
        aria-label={t('map.layers.time.earlier', { name: layer.name })}
        className={STEP_CLASS}
      >
        <ChevronLeft className="h-4 w-4" aria-hidden="true" />
      </button>
      <select
        aria-label={t('map.layers.time.label', { name: layer.name })}
        value={time?.value ?? ''}
        onChange={e => onChange(steps.find(({ value }) => value === e.target.value) ?? null)}
        className="min-w-0 flex-1 rounded border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 px-1 py-0.5 text-neutral-700 dark:text-neutral-200"
      >
        <option value="">{t('map.layers.time.current')}</option>
        {options}
      </select>
      <button
        type="button"
        onClick={() => step('later')}
        aria-disabled={!near.later}
        aria-label={t('map.layers.time.later', { name: layer.name })}
        className={STEP_CLASS}
      >
        <ChevronRight className="h-4 w-4" aria-hidden="true" />
      </button>
    </div>
  )
}

interface OverlayTimeProps extends Omit<TimeSelectProps, 'steps' | 'format'> {
  /** The map still shows the former time, because the images of the chosen one take long. */
  slow: boolean
}

/**
 * On the main map for an overlay with times: the one it shows, whether it has
 * data for it and, unfolded, the choice. The layer list would cover the map on
 * a phone while the user looks for a time.
 */
export default function OverlayTime({ layer, time, onChange, slow }: OverlayTimeProps) {
  const { t, i18n } = useTranslation()
  const [open, setOpen] = useState(false)
  const contentId = useId()
  const format = useMemo(() => timeFormatter(i18n.language), [i18n.language])
  const { data, isLoading, isError } = useQuery({
    queryKey: ['map-times', layer.url_template],
    queryFn: ({ signal }) => loadTimes(layer, signal),
    enabled: open,
    ...ALWAYS_FRESH,
  })
  const steps = useMemo(() => {
    const listed = data ?? []
    // The service may have dropped the chosen time meanwhile.
    if (time === null || listed.some(({ value }) => value === time.value)) return listed
    return [...listed, time].sort((a, b) => b.at - a.at)
  }, [data, time])
  const { data: check } = useQuery({
    queryKey: ['map-time-check', layer.url_template, time?.value],
    queryFn: ({ signal }) => checkOverlayTime(layer, time!.value, signal),
    enabled: time !== null,
    ...ALWAYS_FRESH,
  })
  const warnings = [
    open && isError && t('map.layers.time.unreachable'),
    open && data?.length === 0 && t('map.layers.time.none'),
    !slow && check === 'no_data' && t('map.layers.time.noData'),
    !slow && check === 'failed' && t('map.layers.time.failed'),
  ].filter(text => text !== false)
  return (
    <div
      className={`pointer-events-auto max-w-full rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm shadow-md text-xs text-neutral-600 dark:text-neutral-300 ${open ? 'w-80' : ''}`}
    >
      <button
        type="button"
        onClick={() => setOpen(o => !o)}
        aria-expanded={open}
        aria-controls={contentId}
        className="flex w-full items-center gap-1.5 px-2.5 py-1 font-medium rounded-lg hover:bg-neutral-100 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
      >
        <Clock className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
        <span className="min-w-0 truncate">{layer.name}</span>{' '}
        <span className="shrink-0 tabular-nums text-neutral-900 dark:text-neutral-100">
          {time ? format(time) : t('map.layers.time.current')}
        </span>
        <ChevronDown
          className={`ml-auto h-3.5 w-3.5 shrink-0 transition-transform ${open ? '' : 'rotate-180'}`}
          aria-hidden="true"
        />
      </button>
      <div id={contentId} hidden={!open} className="px-1.5 pb-1.5">
        {open && <TimeSelect layer={layer} time={time} onChange={onChange} steps={steps} format={format} />}
      </div>
      <div role="status" className="px-2.5 text-[11px] [&>p]:pb-1.5">
        {open && isLoading && <p>{t('map.layers.time.loading')}</p>}
        {slow && <p>{t('map.layers.time.drawing')}</p>}
        {warnings.map(text => (
          <p key={text} className="text-amber-700 dark:text-amber-300">
            {text}
          </p>
        ))}
      </div>
    </div>
  )
}
