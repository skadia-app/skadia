import type { CheckpointControl, CheckpointControlGeometryShape } from '@/api/segments'
import { circlePolygon, geometryCenter, squarePolygon } from '@/lib/geoUtils'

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
      geometry: squarePolygon(coord, radius),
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
  return geometryCenter(control.geometry as GeoJSON.Geometry | undefined)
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
      geometry: circlePolygon(coord, radius).geometry,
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
