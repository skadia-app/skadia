import { locateDistance } from '@/hooks/routePlanner/routeAxis'
import { validateSegmentCourse } from '@/lib/segmentCourse'
import { haversineM } from '@/lib/geoUtils'
import { isLoop, type FixedEnds, type MovingPoint } from './drawnLine'
import { courseSlice, pointAtMetres, type CoursePoint, type CourseRange, type MeasuredCourse } from './measuredCourse'

export type PieceKind = 'redraw' | 'start' | 'end'
export interface CoursePiece {
  kind: PieceKind
  range: CourseRange
  fixed: FixedEnds
}

export function startPiece(line: MeasuredCourse, range: CourseRange, kind: PieceKind): CoursePiece {
  const [start, finish] = [line.coords[0], line.coords[line.coords.length - 1]]
  if (kind !== 'redraw') return { kind, range, fixed: { from: kind === 'start' ? start : finish } }
  const gap = haversineM(start[1], start[0], finish[1], finish[0])
  const isLargerPart = range[1] - range[0] > line.lengthM / 2
  const fixed = {
    from: pointAtMetres(line, range[0]),
    to: pointAtMetres(line, range[1]),
    isLoop: isLargerPart && isLoop(gap, line.lengthM),
  }
  return { kind, range, fixed }
}

/** Only the newly drawn extension runs against the course when drawing outwards at the start. */
export function joinPiece(
  line: MeasuredCourse,
  { kind, range: [a, b] }: CoursePiece,
  piece: CoursePoint[],
): CoursePoint[] {
  if (kind === 'start') return [...piece.slice(1).reverse(), ...line.coords]
  if (kind === 'end') return [...line.coords, ...piece.slice(1)]
  const before = courseSlice(line, [0, a])
  const after = courseSlice(line, [b, line.lengthM])
  // A straight replacement inside one edge did not actually cut it.
  if (piece.length === 2 && courseSlice(line, [a, b]).length <= 2) return line.coords
  return [...before, ...piece.slice(1, -1), ...after]
}

/** Like `joinPiece`, in two parts: without the lines beside a point of the piece that is being dragged. */
export function joinAround(
  line: MeasuredCourse,
  { kind, range: [a, b] }: CoursePiece,
  [before, after]: MovingPoint['rest'],
): CoursePoint[][] {
  if (kind === 'start') return [[...after].reverse(), [...before.slice(1).reverse(), ...line.coords]]
  if (kind === 'end') return [[...line.coords, ...before.slice(1)], after]
  return [
    [...courseSlice(line, [0, a]), ...before.slice(1)],
    [...after.slice(0, -1), ...courseSlice(line, [b, line.lengthM])],
  ]
}

/** Read both boundaries from the joined line, avoiding a second sum of rounded distances. */
export function pieceRange(
  line: MeasuredCourse,
  piece: CoursePiece,
  size: number,
  preview: MeasuredCourse,
): CourseRange {
  const { distancesM } = preview
  if (piece.kind === 'start') return [0, distancesM[size - 1]]
  if (piece.kind === 'end') return [line.lengthM, preview.lengthM]
  const { index, t } = locateDistance(line.distancesM, piece.range[0])
  const first = index + Number(t > 0)
  return [distancesM[first], distancesM[first + size - 1]]
}

function sameCourse(points: CoursePoint[], baseline: CoursePoint[], reversed = false) {
  return (
    points.length === baseline.length &&
    points.every(([x, y], i) => {
      const [u, v] = baseline[reversed ? baseline.length - 1 - i : i]
      return x === u && y === v
    })
  )
}

export function checkDraft(points: CoursePoint[], baseline: CoursePoint[]) {
  if (points === baseline || sameCourse(points, baseline)) return { changed: false }
  const reason = sameCourse(points, baseline, true) ? 'reversed' : validateSegmentCourse(points)
  return { changed: true, reason }
}
