/** Drags a point of the line on the map. */
import type { RefObject } from 'react'
import { lngNear } from '@/lib/catmull-rom'
import type * as maplibregl from '@/lib/maplibre'
import type { LatestDrawing } from './drawingHits'
import { CHANGE_SOURCE, collection, lineFeature, pointFeatures, setData, type EndLabels } from './drawingLayers'
import { aroundPoint, type MovingPoint, type Position } from './drawnLine'

/** Only the point and the lines beside it change until it is released. Then the line gets its new place. */
export function createMoveTool(map: maplibregl.Map, latest: LatestDrawing, labels: RefObject<EndLabels>) {
  let moved: MovingPoint | null = null
  let to: Position | null = null
  return {
    start: (id: number) => {
      const { path, fixed, startMove } = latest.current
      moved = aroundPoint(path, id, fixed)
      to = null
      startMove(id)
    },
    follow: (at: Position) => {
      // An undo in between has ended the move.
      if (!moved || !latest.current.isMoving()) return
      to = at
      const { point, rest } = moved
      const line = [...rest[0].slice(-1), [at.lng, at.lat], ...rest[1].slice(0, 1)]
      const beside = line.length > 1 ? [lineFeature(line.map(([lng, lat]) => [lngNear(lng, at.lng), lat]))] : []
      const drawing = { path: latest.current.path, selected: point }
      const points = pointFeatures([{ ...point, lng: at.lng, lat: at.lat }], drawing, labels.current)
      setData(map, CHANGE_SOURCE, collection([...beside, ...points]))
    },
    finish: () => {
      const { moveTo, finishMove } = latest.current
      if (moved && to) moveTo(moved.point.id, to)
      finishMove()
      moved = null
    },
    cancel: () => {
      moved = null
      latest.current.cancelMove()
    },
  }
}
