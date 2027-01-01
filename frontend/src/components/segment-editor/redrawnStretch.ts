/** What becomes of the line when a stretch of it is drawn again. Nothing here chooses between several stretches. */
import { worldXToLng, worldYToLat } from '@/lib/webMercator'
import { isLoop, MAX_LINE_POINTS, type DrawnPath, type FixedEnds, type Position, type Replacement } from './drawnLine'
import { distanceTo, px, sampleAt, strokeLine, strokePoints, ways, type Sample, type Stroke } from './freehandStroke'

/** Why a stroke leaves the line as it is. */
export type RedrawProblem = 'severalParts' | 'aroundLoop' | 'offLine' | 'interrupted' | 'noRoom'

export interface LinePlace extends Position {
  /** Counts the coordinates of the line on the map: 2.5 is halfway from the third to the fourth. */
  order: number
}

/** Where a stroke begins or ends on the line. */
export interface StretchEnd {
  closest: LinePlace
  /** The nearest of the points that the map shows and the ends of the line, if one is within reach. */
  point: LinePlace | null
  /** The nearest of them on the way to the start, and to the finish. Both are the closest place if it is a point. */
  before: LinePlace | null
  after: LinePlace | null
  /** The part of the line within reach of the pointer. */
  pass: [first: number, last: number]
  /** Degrees from the line to the copy of it near the pointer. */
  shift: number
  /** Pixels on the screen to the closest place of the beginning. On a tilted map, its own distances tell nothing. */
  gap: number
}

export interface RedrawPlan extends Replacement {
  /** What the line loses, as the map shows it. */
  dropped: Position[]
  /** The stroke, joined to the line. */
  drawn: Position[]
}

interface Line {
  path: Pick<DrawnPath, 'mapCoords' | 'pointIndex'>
  fixed?: FixedEnds
}

/**
 * A loop has a second way between two places, across its start and finish. Those stay where they are, so that it cannot
 * be replaced, but it may be the one that was meant. Short strokes leave no doubt. Parts of the length of the line.
 */
const LONGEST_DROPPED = 1 / 3
const LONGEST_STROKE = 1 / 2

export function planRedraw(
  { path: { mapCoords, pointIndex }, fixed }: Line,
  start: StretchEnd,
  end: StretchEnd,
  stroke: Stroke,
  /** How far the pointer hits the line, in pixels. */
  radius: number,
): RedrawPlan | RedrawProblem {
  const finish = mapCoords.length - 1
  const coords = mapCoords.map(([lng, lat]): Position => ({ lng, lat }))

  // A stroke that returns to where it began is added there as it was drawn, and nothing is lost.
  const isDetour = end.closest.order >= start.pass[0] && end.closest.order <= start.pass[1] && end.gap <= radius
  const isBackwards = !isDetour && start.closest.order > end.closest.order
  const [first, last] = isDetour ? detourJoints(start) : isBackwards ? joints(end, start) : joints(start, end)

  const between = coords.slice(Math.floor(first.order) + 1, Math.ceil(last.order))
  const dropped = isDetour ? [] : [first, ...between, last]
  if (isAroundLoop(coords, !!fixed?.isLoop, dropped, stroke, start.shift, px(radius, stroke.zoom))) return 'aroundLoop'

  const [join, leave] = isBackwards ? [last, first] : [first, last]
  const joined: Stroke = { ...stroke, from: join }
  const drawn = strokeLine(joined, leave)
  const points = strokePoints(joined, leave, drawn)
  if (isBackwards) points.reverse()

  const replacement = replacePoints(pointIndex, fixed, finish, first, last, points)
  const { before, after } = replacement
  if (before + replacement.points.length + pointIndex.length - after > MAX_LINE_POINTS) return 'noRoom'
  return { ...replacement, dropped, drawn }
}

/** Points nearby are where the stretch begins and ends, so that no bit of the line is left beside it. */
const joints = (from: StretchEnd, to: StretchEnd): [LinePlace, LinePlace] => [
  from.before ?? from.closest,
  to.after ?? to.closest,
]
const detourJoints = ({ point, closest }: StretchEnd): [LinePlace, LinePlace] => [point ?? closest, point ?? closest]

/** Adds the places at which the stroke joins the line, unless there are points already. */
function replacePoints(
  pointIndex: number[],
  fixed: FixedEnds | undefined,
  finish: number,
  first: LinePlace,
  last: LinePlace,
  points: Position[],
): Replacement {
  const count = pointIndex.length
  // A detour passes its place twice. At the finish, the finish itself comes after it.
  const isAtFinish = first.order === finish
  const before = pointIndex.filter(i => (isAtFinish ? i < finish : i <= first.order)).length
  const next = pointIndex.findIndex((i, point) => point >= before && i >= last.order)
  const after = next < 0 ? count : next
  const hasFirst = pointIndex[before - 1] === first.order || (!!fixed && first.order === 0)
  const hasLast = pointIndex[after] === last.order || (!!fixed?.to && last.order === finish)
  const added = [...(hasFirst ? [] : [first]), ...points, ...(hasLast ? [] : [last])]
  // Between two fixed ends, a line without any point would be one that nobody has begun to draw.
  if (before + added.length + count - after === 0) added.push(middle(first, last))
  return { before, after, points: added.map(({ lng, lat }) => ({ lng, lat })) }
}

function middle(a: Position, b: Position): Position {
  const [from, to] = [sampleAt(a), sampleAt(b)]
  return { lng: worldXToLng((from.x + to.x) / 2, 0), lat: worldYToLat((from.y + to.y) / 2, 0) }
}

const distance = (a: Sample, b: Sample) => Math.hypot(a.x - b.x, a.y - b.y)
const length = (samples: Sample[]) => ways(samples).at(-1) ?? 0

/** Whether the line is a loop and the stroke may have been meant for its other side. */
function isAroundLoop(
  line: Position[],
  isPartOfLoop: boolean,
  dropped: Position[],
  stroke: Stroke,
  shift: number,
  reach: number,
): boolean {
  const samples = line.map(({ lng, lat }) => sampleAt({ lng: lng + shift, lat }))
  const [start, finish] = [samples[0], samples[samples.length - 1]]
  const whole = length(samples)
  if (!isPartOfLoop && !isLoop(distance(start, finish), whole)) return false
  if (length(dropped.map(sampleAt)) > LONGEST_DROPPED * whole) return true
  if (length(stroke.samples) > LONGEST_STROKE * whole) return true
  return stroke.samples.some((sample, i) => {
    const previous = stroke.samples[Math.max(0, i - 1)]
    return distanceTo(start, previous, sample) <= reach && distanceTo(finish, previous, sample) <= reach
  })
}
