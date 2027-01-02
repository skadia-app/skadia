import { apiClient } from './client'

/** A day (`YYYY-MM-DD`) or `all`. */
export type GarminSince = string

export interface GarminCounts {
  present: number
  missing: number
  failed: number
  skipped: number
}

export type GarminHealthKind = 'daily' | 'sleep' | 'hrv' | 'weight' | 'fitness_age' | 'courses'

/** How far values are read. */
export interface GarminProgress {
  /** The whole history is read. */
  complete: boolean
  /** The first day with a value. */
  since: string | null
  /** The earliest day that is read. */
  read_back_to: string | null
  /** Days and records that could not be taken over. */
  skipped: number
  problem: string | null
  retry_at: string | null
}

/** One curve of the day. */
export interface GarminCurve extends GarminProgress {
  kind: 'heart_rate' | 'body_battery' | 'oxygen'
}

export interface GarminHealth extends GarminProgress {
  kind: GarminHealthKind
  enabled: boolean
  /** The curves of `courses`. They share its switch, each is read on its own. */
  parts?: GarminCurve[]
}

export interface GarminConnection {
  id: string
  key_expires_on: string | null
  since: GarminSince
  /** An earlier first day that applies once its selection is confirmed. */
  earlier_since: GarminSince | null
  selection_confirmed: boolean
  /** Minutes between two fetches, 0 for never. */
  interval_minutes: number
  paused: boolean
  throttled_until: string | null
  connected_at: string
  next_fetch_at: string | null
  fetched_at: string | null
  new_activities: number
  problem: string | null
  key_needed: boolean
  counts: GarminCounts | null
  /** One entry per kind, in the order to show. */
  health: GarminHealth[]
}

export interface GarminFailure {
  garmin_activity_id: number
  start_day: string
  reason: string
  attempts: number
  next_attempt_at: string | null
}

export interface GarminState {
  connection: GarminConnection | null
  failures: GarminFailure[]
}

export interface GarminEntry {
  garmin_activity_id: number
  name: string
  sport_type: string | null
  sub_type: string | null
  /** Local time without a zone. */
  started_at_local: string
  elapsed_time_s: number | null
  distance_m: number | null
}

export interface GarminComparison {
  connection: GarminConnection
  since: GarminSince
  present: number
  missing: GarminEntry[]
  failed: GarminEntry[]
  skipped: GarminEntry[]
}

export interface GarminKey {
  api_key: string
  key_expires_on: string | null
}

export interface GarminSelection {
  connection_id: string
  since: GarminSince
  /** Missing entries to leave out. */
  skip: number[]
  /** Skipped or failed entries to import. */
  load: number[]
}

export type GarminSettings = Partial<
  Pick<GarminConnection, 'since' | 'interval_minutes' | 'paused' | 'key_expires_on'>
> & {
  health?: Partial<Record<GarminHealthKind, boolean>>
}

const PATH = '/import/garmin/connection'

/** A server of the previous version does not name health values. */
const withHealth = (c: GarminConnection): GarminConnection => ({ ...c, health: c.health ?? [] })

async function change(path: string, method: string, body?: unknown): Promise<GarminConnection> {
  return withHealth((await apiClient<{ connection: GarminConnection }>(PATH + path, { method, body })).connection)
}

export async function fetchGarminState(): Promise<GarminState> {
  const state = await apiClient<{ connection: GarminConnection | null; failures?: GarminFailure[] }>(PATH)
  return { connection: state.connection && withHealth(state.connection), failures: state.failures ?? [] }
}

/** Without `since`, the server takes the last 30 days, without `health` no health values. */
export const connectGarmin = (key: GarminKey & { since?: GarminSince; health?: boolean }) => change('', 'POST', key)
export const replaceGarminKey = (key: GarminKey) => change('/key', 'PUT', key)
export const updateGarminSettings = (settings: GarminSettings) => change('', 'PATCH', settings)
export const fetchFromGarmin = () => change('/fetch', 'POST')
export const retryGarminFailures = () => change('/retry', 'POST')
export const selectGarminActivities = (selection: GarminSelection) => change('/selection', 'POST', selection)
export async function compareGarmin(): Promise<GarminComparison> {
  const found = await apiClient<GarminComparison>(`${PATH}/compare`, { method: 'POST' })
  return { ...found, connection: withHealth(found.connection) }
}
export const disconnectGarmin = () => apiClient<void>(PATH, { method: 'DELETE' })
