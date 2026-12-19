import type { CheckpointControl, CheckpointControlGeometryShape } from '@/api/segments'

function checkpointPointRadiusGeometry(coord: [number, number], radiusM: number): GeoJSON.Polygon {
  const steps = 48
  const latRad = (coord[1] * Math.PI) / 180
  const latDelta = radiusM / 111_320
  const lngDelta = radiusM / (111_320 * Math.max(Math.cos(latRad), 0.01))
  const ring: [number, number][] = []
  for (let i = 0; i <= steps; i++) {
    const angle = (i / steps) * Math.PI * 2
    ring.push([coord[0] + Math.cos(angle) * lngDelta, coord[1] + Math.sin(angle) * latDelta])
  }
  return { type: 'Polygon', coordinates: [ring] }
}

function checkpointSquareGeometry(coord: [number, number], radiusM: number): GeoJSON.Polygon {
  const latDelta = radiusM / 111_320
  const lngDelta = radiusM / (111_320 * Math.max(Math.cos((coord[1] * Math.PI) / 180), 0.01))
  return {
    type: 'Polygon',
    coordinates: [
      [
        [coord[0] - lngDelta, coord[1] - latDelta],
        [coord[0] + lngDelta, coord[1] - latDelta],
        [coord[0] + lngDelta, coord[1] + latDelta],
        [coord[0] - lngDelta, coord[1] + latDelta],
        [coord[0] - lngDelta, coord[1] - latDelta],
      ],
    ],
  }
}

export function createCheckpointControlAtCoordinate(
  coord: [number, number],
  options: {
    sequenceIndex: number
    role: 'start' | 'checkpoint' | 'finish'
    shape: Exclude<CheckpointControlGeometryShape, 'multipolygon'>
    radiusM: number
  },
): CheckpointControl {
  const radius = Math.min(5000, Math.max(1, options.radiusM))
  if (options.shape === 'polygon') {
    return {
      sequence_index: options.sequenceIndex,
      role: options.role,
      primitive: 'area',
      geometry_shape: 'polygon',
      geometry: checkpointSquareGeometry(coord, radius),
      required: true,
    }
  }
  return {
    sequence_index: options.sequenceIndex,
    role: options.role,
    primitive: options.shape === 'circle' ? 'area' : 'point',
    geometry_shape: options.shape,
    geometry: { type: 'Point', coordinates: coord },
    hit_radius_m: options.shape === 'point' ? radius : undefined,
    area_radius_m: options.shape === 'circle' ? radius : undefined,
    required: true,
  }
}

export function checkpointControlCenter(control: CheckpointControl): [number, number] | null {
  const geometry = control.geometry as { type?: string; coordinates?: unknown } | undefined
  if (geometry?.type === 'Point' && Array.isArray(geometry.coordinates) && geometry.coordinates.length >= 2) {
    const [lng, lat] = geometry.coordinates
    if (typeof lng === 'number' && typeof lat === 'number') return [lng, lat]
  }
  if (!geometry?.coordinates) return null
  const coords: [number, number][] = []
  const collect = (value: unknown): void => {
    if (!Array.isArray(value)) return
    if (value.length >= 2 && typeof value[0] === 'number' && typeof value[1] === 'number') {
      coords.push([value[0], value[1]])
      return
    }
    value.forEach(collect)
  }
  collect(geometry.coordinates)
  if (coords.length === 0) return null
  const [lng, lat] = coords.reduce(([lngSum, latSum], coord) => [lngSum + coord[0], latSum + coord[1]], [0, 0])
  return [lng / coords.length, lat / coords.length]
}

export function buildCheckpointControlPreviewData(
  controls: CheckpointControl[],
  labels: { start: string; finish: string } = { start: 'Start', finish: 'Finish' },
): GeoJSON.FeatureCollection {
  const centers = controls.map(control => checkpointControlCenter(control))
  const connectorCoords = centers.filter((coord): coord is [number, number] => coord !== null)
  const features: GeoJSON.Feature[] = []
  if (connectorCoords.length >= 2) {
    features.push({
      type: 'Feature',
      properties: { kind: 'connector' },
      geometry: { type: 'LineString', coordinates: connectorCoords },
    })
  }
  controls.forEach((control, idx) => {
    const coord = centers[idx]
    const geometry = control.geometry as GeoJSON.Geometry | undefined
    if (control.geometry_shape === 'polygon' && geometry?.type === 'Polygon') {
      features.push({
        type: 'Feature',
        properties: { kind: 'area' },
        geometry,
      })
      return
    }
    if (control.geometry_shape === 'multipolygon' && geometry?.type === 'MultiPolygon') {
      features.push({
        type: 'Feature',
        properties: { kind: 'area' },
        geometry,
      })
      return
    }
    if (!coord) return
    const radius = control.geometry_shape === 'circle' ? control.area_radius_m : control.hit_radius_m
    if (!radius) return
    features.push({
      type: 'Feature',
      properties: { kind: 'area' },
      geometry: checkpointPointRadiusGeometry(coord, radius),
    })
  })
  centers.forEach((coord, idx) => {
    if (!coord) return
    features.push({
      type: 'Feature',
      properties: {
        kind: 'control',
        label: idx === 0 ? labels.start : idx === controls.length - 1 ? labels.finish : String(idx + 1),
      },
      geometry: { type: 'Point', coordinates: coord },
    })
  })
  return {
    type: 'FeatureCollection',
    features,
  }
}

export function normalizeCheckpointControlOrder(controls: CheckpointControl[]): CheckpointControl[] {
  return controls.map((control, idx, all) => ({
    ...control,
    sequence_index: idx,
    role: idx === 0 ? 'start' : idx === all.length - 1 ? 'finish' : 'checkpoint',
  }))
}
