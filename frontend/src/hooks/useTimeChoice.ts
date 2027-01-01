import { useEffect, useEffectEvent, useMemo, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { checkOverlayTime } from '@/lib/overlayTimeCheck'
import { neighbours, type TimeStep, timesAround } from '@/lib/wmsTime'
import { useOverlayService } from './useOverlayService'
import { type Played, useTimePlayback } from './useTimePlayback'

/** The list of times is loaded again when it is used after this time. */
const OUTDATED_MS = 5 * 60_000

/** The map changes to a time of the slider when it has rested there. */
const SETTLED_MS = 200

/** Keeps a chosen time that the service may have dropped meanwhile. */
function withChosen(listed: TimeStep[], time: TimeStep | null): TimeStep[] {
  if (time === null || listed.some(({ value }) => value === time.value)) return listed
  return [...listed, time].sort((a, b) => b.at - a.at)
}

/** The times on the slider: around `centre` or the present, but always with the chosen one. */
function sectionOf(steps: TimeStep[], centre: number | undefined, time: TimeStep | null): TimeStep[] {
  const section = timesAround(steps, centre ?? Date.now())
  const missing = time !== null && !section.some(({ value }) => value === time.value)
  return missing ? timesAround(steps, time.at) : section
}

export interface OverlayTimeState {
  layer: MapLayer | UserMapLayer
  /** Null for the current state. */
  time: TimeStep | null
  /** The known image of the current state, once it is in view. */
  current?: TimeStep
  onChange: (time: TimeStep | null) => void
  /** The chosen time once all its images are in view. */
  inView: string | undefined
  /** Some images could not be loaded. */
  incomplete: boolean
}

/** Whether there is data for a time. While playing only for one that lacks images. */
function useTimeCheck({ layer, time, inView, incomplete }: OverlayTimeState, playing: boolean) {
  const lacking = incomplete && time !== null && inView === time.value
  const { data, isError } = useQuery({
    queryKey: ['map-time-check', layer.url_template, time?.value],
    queryFn: ({ signal }) => checkOverlayTime(layer, time!.value, signal),
    enabled: time !== null && (!playing || lacking),
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    networkMode: 'always',
  })
  return { check: data, checking: lacking && data === undefined && !isError }
}

/** The times of an overlay to choose from, one by one, on a slider or played. They are loaded when it is `open`. */
export function useTimeChoice(state: OverlayTimeState, open: boolean) {
  const { layer, time, inView, onChange } = state
  const service = useOverlayService(layer, { enabled: open, staleTime: OUTDATED_MS })
  const anchor = time ?? state.current ?? null
  const listed = service.data?.times
  const steps = useMemo(() => withChosen(listed ?? [], time), [listed, time])

  const [played, setPlayed] = useState<Played | null>(null)
  const playing = played !== null
  const { check, checking } = useTimeCheck(state, playing)
  const { play, stop } = useTimePlayback({
    played,
    setPlayed,
    time,
    inView: checking ? undefined : inView,
    failed: check === 'no_data' || check === 'failed',
    onChange,
  })

  // The slider keeps its section while the user moves within it.
  const [centre, setCentre] = useState(time?.at)
  const middle = state.current?.at ?? centre
  const around = useMemo(() => sectionOf(steps, middle, anchor), [steps, middle, anchor])
  // A time the slider passes, with the section it is in.
  const [passed, setPassed] = useState<{ step: TimeStep; section: TimeStep[] } | null>(null)
  const section = passed?.section ?? around

  // Counts what the user does, so that an answer that comes late changes nothing.
  const actions = useRef(0)
  const [awaited, setAwaited] = useState(false)
  useEffect(() => () => void actions.current++, [])
  const isOutdated = () => Date.now() - Math.max(service.dataUpdatedAt, service.errorUpdatedAt) > OUTDATED_MS

  function begin(): number {
    stop()
    setPassed(null)
    setAwaited(false)
    return ++actions.current
  }
  function show(next: TimeStep | null) {
    if (next === null || !section.some(({ value }) => value === next.value)) setCentre(next?.at)
    else if (state.current) setCentre(state.current.at)
    onChange(next)
  }
  /** Calls `act` with the times the service has at the moment. */
  async function withTimes(act: (times: TimeStep[]) => void) {
    const action = begin()
    if (!isOutdated()) return act(steps)
    setAwaited(true)
    const { data } = await service.refetch({ cancelRefetch: false })
    if (action !== actions.current) return
    setAwaited(false)
    act(withChosen(data?.times ?? [], time))
  }

  function choose(next: TimeStep | null) {
    begin()
    show(next)
    if (isOutdated()) void service.refetch({ cancelRefetch: false })
  }
  const settle = useEffectEvent(() => choose(passed?.step ?? null))
  useEffect(() => {
    if (!passed) return
    const timer = setTimeout(settle, SETTLED_MS)
    return () => clearTimeout(timer)
  }, [passed])

  return {
    service,
    steps,
    section,
    /** The time to name, null for the current state. */
    named: passed?.step ?? time,
    anchor: passed?.step ?? anchor,
    current: state.current,
    check,
    playing,
    /** The list of times is loading, and the user waits for it. */
    loading: open && (service.isLoading || awaited),
    choose,
    step: (direction: 'earlier' | 'later') => {
      const nextOf = (times: TimeStep[]) => neighbours(times, anchor, Date.now())[direction]
      if (!isOutdated() && !nextOf(steps)) return
      void withTimes(times => {
        const next = nextOf(times)
        if (next) show(next)
      })
    },
    slide: (step: TimeStep) => {
      begin()
      setPassed({ step, section })
    },
    play: () =>
      void withTimes(times => {
        // The user has left while the list was loading.
        if (document.visibilityState === 'hidden') return
        // The slider stays where it is, also when the present moves on.
        const from = middle ?? Date.now()
        setCentre(from)
        play(sectionOf(times, from, anchor))
      }),
    stop: () => void begin(),
  }
}
