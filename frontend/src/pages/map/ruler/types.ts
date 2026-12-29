import type { MapCoordinates } from '@/lib/mapCoordinates'
import type { ProfileConfig } from '@/lib/routingProfiles'
import type { RoutingFailureStatus } from '@/hooks/routePlanner/routingErrors'

export type Point = MapCoordinates
export type WayProfile = { engine: 'badrouter'; config: ProfileConfig } | { engine: 'brouter'; name: string }
export interface Measurement {
  points: Point[]
  closed: boolean
  mode: 'air' | 'ways'
  profile: WayProfile | null
  elevation: boolean
}
export type Selection = { kind: 'point' | 'leg'; index: number }
export type Placement = { kind: 'append' } | { kind: 'move' | 'insert'; index: number }
export type Problem = 'duplicate' | 'outside' | 'antipodal' | 'tooFew'
export type LegError = RoutingFailureStatus | 'outside' | 'fallback'
export interface Leg {
  path: Point[]
  approaches: Point[][]
  length: number
  error?: LegError
  pending?: boolean
}
export interface Sample {
  point: Point
  distance: number
  height: number | null
}
export type Span = [number, number]
