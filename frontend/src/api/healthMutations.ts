import { apiClient } from './client'
import type { HealthBloodPressureEntry, HealthDailySummary, HealthWeightEntry } from './health'

/** A person waits for the answer, so a hanging connection counts as failed. */
const post = <T>(path: string, body: unknown) =>
  apiClient<T>(path, { method: 'POST', body, signal: AbortSignal.timeout(30_000) })

// ── Blood Pressure ────────────────────────────────────────────────────────────

export interface BloodPressureCreateInput {
  override?: boolean
  measured_at: string // RFC3339
  systolic: number
  diastolic: number
  pulse?: number
}

export async function createBloodPressure(data: BloodPressureCreateInput): Promise<HealthBloodPressureEntry> {
  return post<HealthBloodPressureEntry>('/health/blood-pressure', data)
}

// ── Resting heart rate ────────────────────────────────────────────────────────

export interface RestingHeartRateCreateInput {
  override?: boolean
  measured_at: string // RFC3339
  resting_heart_rate: number
}

export async function createRestingHeartRate(data: RestingHeartRateCreateInput): Promise<HealthDailySummary> {
  return post<HealthDailySummary>('/health/resting-heart-rate', data)
}

// ── Weight ────────────────────────────────────────────────────────────────────

export interface WeightCreateInput {
  override?: boolean
  measured_at_utc: string // RFC3339
  weight_g: number
  bmi?: number | null
  body_fat_pct?: number | null
  muscle_mass_g?: number | null
  bone_mass_g?: number | null
  subcutaneous_fat_pct?: number | null
  protein_pct?: number | null
  skeletal_muscle_pct?: number | null
  lean_body_mass_g?: number | null
  total_body_water_l?: number | null
}

export async function createWeightEntry(data: WeightCreateInput): Promise<HealthWeightEntry> {
  return post<HealthWeightEntry>('/health/weight', data)
}
