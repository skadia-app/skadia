import { useEffect, useMemo, useRef, useState } from 'react'
import { fetchActivity, fetchActivityStreams } from '@/api/activities'
import { ApiError } from '@/api/client'
import { fetchCourseActivities, type CourseActivity, type CoursePass } from '@/api/segments'
import { locateDistance } from '@/hooks/routePlanner/routeAxis'
import { moveRangeEnd, type IndexRange } from '@/hooks/useRangeBrush'
import type { CourseRange, Mark, MeasuredCourse } from './measuredCourse'
import {
  chooseVisit,
  closestVisit,
  extensionPiece,
  needsApproval,
  sourceVisits,
  runsBack,
  type Visit,
  measuredRecording,
  passRange,
  preferredPass,
  recordedPoints,
  rideSection,
  type Recording,
} from './rideCourse'

type LoadError = ApiError | 'tooFar' | 'deleted' | 'noTrack' | 'loadError'
type Picked = { activity: CourseActivity; points: Recording; line: MeasuredCourse }
type RangeChoice = { pass: CoursePass; range: IndexRange; reversed: boolean }
function selection(points: Recording, pass: CoursePass): RangeChoice {
  return { pass, range: passRange(points, pass), reversed: pass.reversed }
}

type Source = {
  activity: Awaited<ReturnType<typeof fetchActivity>>
  line: MeasuredCourse
  points: Recording
  visits: Visit[]
  side: Mark
}

function useExtension(draft: MeasuredCourse) {
  const [source, setSource] = useState<Source>()
  const [placement, setPlacement] = useState<ReturnType<typeof chooseVisit>>()
  function changeVisit(visit: Visit) {
    setPlacement(chooseVisit(visit))
  }
  function load(next: Source) {
    setSource(next)
    changeVisit(closestVisit(next.visits))
  }
  function clear() {
    setSource(undefined)
    setPlacement(undefined)
  }
  const from = placement?.visit.at
  const returns = useMemo(
    () => (source && from !== undefined ? runsBack(draft, source.side, source.line, from) : undefined),
    [draft, source, from],
  )
  if (!source || !placement || !returns) return { load, clear }
  const { line, side } = source
  const { visit, end, confirmed } = placement
  function moveEnd(m: number) {
    const next = Math.max(0, Math.min(m, line.lengthM))
    setPlacement(old => (old?.visit === visit ? { ...old, end: next } : old))
    return next
  }
  const piece = end === visit.at ? undefined : extensionPiece(draft, side, line, visit, end)
  const marks = {
    active: side,
    range: [end, end] as CourseRange,
    select: () => {},
    move: (_: Mark, m: number): CourseRange => {
      const at = moveEnd(m)
      return [at, at]
    },
  }
  return {
    load,
    clear,
    extension: {
      ...source,
      ...placement,
      piece,
      marks,
      moveEnd,
      changeVisit,
      backtracks: returns(end),
      canApply: !!piece && (!needsApproval(visit.offset) || confirmed),
      confirm: (confirmed: boolean) => setPlacement({ ...placement, confirmed }),
    },
  }
}

export function useCourseRide(segmentID: string, draft: MeasuredCourse) {
  const { extension, load, clear } = useExtension(draft)
  const [sourceSide, setSourceSide] = useState<Mark>()
  const [open, setOpen] = useState(false)
  const [page, setPage] = useState<{ activities: CourseActivity[]; next: string }>({ activities: [], next: '' })
  const [emptyPage, setEmptyPage] = useState(false)
  const [row, setRow] = useState<string>()
  const [picking, setPicking] = useState(false)
  const [picked, setPicked] = useState<Picked>()
  const [choice, choose] = useState<RangeChoice>()
  const [mapRange, fitRange] = useState<IndexRange>()
  const [active, select] = useState<Mark>('start')
  const [loading, setLoading] = useState(false)
  const [failure, setFailure] = useState<LoadError>()
  const retry = useRef<() => void>(null)
  const request = useRef<AbortController>(null)
  useEffect(() => () => request.current?.abort(), [])
  function abort() {
    request.current?.abort()
    setLoading(false)
    setFailure(undefined)
    retry.current = null
  }
  function run<T>(load: (signal: AbortSignal) => Promise<T>, accept: (value: T) => void, recording = false) {
    abort()
    const controller = new AbortController()
    request.current = controller
    retry.current = () => run(load, accept, recording)
    setLoading(true)
    void load(controller.signal)
      .then(result => {
        if (controller.signal.aborted) return
        setLoading(false)
        accept(result)
      })
      .catch((error: unknown) => {
        if (controller.signal.aborted) return
        setLoading(false)
        if (recording && error instanceof ApiError && error.status === 404) setFailure('deleted')
        else setFailure(error instanceof ApiError ? error : 'loadError')
      })
  }
  function more(cursor: string) {
    setRow(undefined)
    setPicking(false)
    setEmptyPage(false)
    run(
      signal => fetchCourseActivities(segmentID, cursor, signal),
      result => {
        setEmptyPage(result.activities.length === 0)
        setPage(old => ({
          activities: cursor ? [...old.activities, ...result.activities] : result.activities,
          next: result.next,
        }))
      },
    )
  }
  function start() {
    setPage({ activities: [], next: '' })
    setOpen(true)
    more('')
  }
  function selectPass(points: Recording, pass: CoursePass) {
    const next = selection(points, pass)
    choose(next)
    fitRange(next.range)
    select('start')
  }
  function pick(activity: CourseActivity) {
    setRow(activity.id)
    setPicking(true)
    run(
      signal => fetchActivityStreams(activity.id, { signal }),
      rows => {
        const points = recordedPoints(rows ?? [])
        if (points.length < 2) {
          setFailure('noTrack')
          return
        }
        setPicked({ activity, points, line: measuredRecording(points) })
        setPicking(false)
        selectPass(points, preferredPass(activity.passes))
      },
      true,
    )
  }
  function extend(side: Mark, id: string) {
    setOpen(true)
    setSourceSide(side)
    fitRange(undefined)
    run(
      signal => Promise.all([fetchActivity(id, signal), fetchActivityStreams(id, { signal })]),
      ([activity, rows]) => {
        const points = recordedPoints(rows ?? [])
        const line = measuredRecording(points)
        if (!line.lengthM) {
          setFailure('noTrack')
          return
        }
        const visits = sourceVisits(line, points, side === 'start' ? draft.coords[0] : draft.coords.at(-1)!)
        if (!visits.length) {
          setFailure('tooFar')
          return
        }
        load({ activity, line, points, visits, side })
      },
      true,
    )
  }
  function cancel() {
    if (picking && loading) {
      abort()
      setPicking(false)
    } else close()
  }
  function close() {
    setPicking(false)
    setRow(undefined)
    clear()
    setSourceSide(undefined)
    abort()
    setOpen(false)
    setPicked(undefined)
    choose(undefined)
  }
  function back() {
    if (!picked) {
      cancel()
      return
    }
    setPicked(undefined)
    choose(undefined)
  }
  const preview = useMemo(
    () => (picked && choice ? rideSection(picked.line, choice.range, choice.reversed) : undefined),
    [picked, choice],
  )
  function metres(range: IndexRange): CourseRange {
    const { distancesM } = picked!.line
    return [distancesM[range[0]], distancesM[range[1]]]
  }
  function move(mark: Mark, m: number) {
    const { index, t } = locateDistance(picked!.line.distancesM, m)
    const range = moveRangeEnd(choice!.range, mark, index + Math.round(t), picked!.points.length)
    choose({ ...choice!, range })
    select(mark)
    return metres(range)
  }
  const marks = picked && choice ? { active, select, move, range: metres(choice.range) } : null
  return {
    listing: open && !sourceSide && !picked,
    sourceSide,
    extend,
    extension,
    canApply: extension?.canApply ?? (!!preview && preview.coords.length >= 2),
    row,
    picking,
    cancel,
    emptyPage,
    selectPass,
    mapRange,
    fitRange,
    open,
    start,
    close,
    back,
    pick,
    picked,
    choice,
    choose,
    page,
    more,
    loading,
    failure,
    retry,
    preview,
    marks: extension?.marks ?? marks,
  }
}
export type RideTool = ReturnType<typeof useCourseRide>
