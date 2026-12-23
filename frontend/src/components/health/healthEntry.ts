import {
  createBloodPressure,
  createRestingHeartRate,
  createWeightEntry,
  type WeightCreateInput,
} from '@/api/healthMutations'
import { parseDecimalInput } from '@/lib/decimalInput'
import { type UnitSystem, weightFromDisplayValue, weightInputUnit, weightToDisplayValue } from '@/lib/units'

interface FieldRule {
  /** Limits in the stored unit. */
  min: number
  max: number
  unit: 'kg' | '%' | 'l' | 'mmHg' | 'bpm'
  whole?: true
}

const mass = { min: 0.1, max: 699, unit: 'kg' } as const
const percent = { min: 0.1, max: 100, unit: '%' } as const

const FIELD_RULES = {
  weight: mass,
  bodyFat: percent,
  muscleMass: mass,
  boneMass: mass,
  leanBodyMass: mass,
  skeletalMuscle: percent,
  protein: percent,
  subcutaneousFat: percent,
  bodyWater: { min: 0.1, max: 699, unit: 'l' },
  systolic: { min: 60, max: 300, unit: 'mmHg', whole: true },
  diastolic: { min: 30, max: 200, unit: 'mmHg', whole: true },
  pulse: { min: 30, max: 250, unit: 'bpm', whole: true },
  restingHeartRate: { min: 20, max: 250, unit: 'bpm', whole: true },
} as const satisfies Record<string, FieldRule>

export type HealthField = keyof typeof FIELD_RULES
export type HealthFieldValues = Partial<Record<HealthField, string>>
export type HealthFieldError = 'range' | 'needsWeight' | 'needsBothPressures'

const WEIGHT_FIELDS = [
  'weight',
  'bodyFat',
  'muscleMass',
  'boneMass',
  'leanBodyMass',
  'skeletalMuscle',
  'protein',
  'subcutaneousFat',
  'bodyWater',
] as const satisfies readonly HealthField[]
const BLOOD_PRESSURE_FIELDS = ['systolic', 'diastolic', 'pulse'] as const satisfies readonly HealthField[]

/** One measurement to store. Its fields are saved together or not at all. */
export interface HealthEntry {
  labelKey: 'healthDialogs.weight' | 'healthDialogs.bloodPressure' | 'healthDialogs.restingHeartRate'
  fields: readonly HealthField[]
  save: (override: boolean) => Promise<unknown>
}

/** Limits and unit of a field as the person sees them. */
export function healthFieldLimits(field: HealthField, units: UnitSystem) {
  const rule: FieldRule = FIELD_RULES[field]
  if (rule.unit !== 'kg') return rule
  // Rounded inwards, so that a shown limit is always accepted.
  return {
    min: Math.ceil(weightToDisplayValue(rule.min, units) * 10) / 10,
    max: Math.floor(weightToDisplayValue(rule.max, units) * 10) / 10,
    unit: weightInputUnit(units),
  }
}

/** The entered value in the stored unit, or null if the field does not accept it. */
function readHealthField(field: HealthField, values: HealthFieldValues, units: UnitSystem): number | null {
  const rule: FieldRule = FIELD_RULES[field]
  const { min, max } = healthFieldLimits(field, units)
  const value = parseDecimalInput(values[field] ?? '')
  if (value == null || value < min || value > max || (rule.whole && !Number.isInteger(value))) return null
  return rule.unit === 'kg' ? weightFromDisplayValue(value, units) : value
}

const grams = (kg: number) => Math.round(kg * 1000)

/**
 * The BMI the API derives from the entered weight and the height on reading, or
 * null without one of them. Keep in step with weightBMI in health_readers.go.
 */
export function previewBmi(values: HealthFieldValues, heightCm: number | null | undefined, units: UnitSystem) {
  const weight = readHealthField('weight', values, units)
  if (weight == null || !heightCm) return null
  return Math.round((grams(weight) * 100) / (heightCm * heightCm)) / 10
}

/** Reads the form: what is wrong with it, or the measurements to store. */
export function readHealthEntries(values: HealthFieldValues, measuredAt: string, units: UnitSystem) {
  const errors: Partial<Record<HealthField, HealthFieldError>> = {}
  const read: Partial<Record<HealthField, number>> = {}
  const isFilled = (field: HealthField) => (values[field] ?? '').trim() !== ''

  for (const field of Object.keys(FIELD_RULES) as HealthField[]) {
    if (!isFilled(field)) continue
    const value = readHealthField(field, values, units)
    if (value == null) errors[field] = 'range'
    else read[field] = value
  }
  if (WEIGHT_FIELDS.some(isFilled) && !isFilled('weight')) errors.weight = 'needsWeight'
  if (BLOOD_PRESSURE_FIELDS.some(isFilled)) {
    for (const field of ['systolic', 'diastolic'] as const) {
      if (!isFilled(field)) errors[field] = 'needsBothPressures'
    }
  }

  const entries: HealthEntry[] = []
  const optionalGrams = (kg: number | undefined) => (kg == null ? undefined : grams(kg))
  const { weight, systolic, diastolic, pulse, restingHeartRate } = read
  if (weight != null) {
    // No BMI: it follows from weight and height on reading.
    const input: WeightCreateInput = {
      measured_at_utc: measuredAt,
      weight_g: grams(weight),
      body_fat_pct: read.bodyFat,
      muscle_mass_g: optionalGrams(read.muscleMass),
      bone_mass_g: optionalGrams(read.boneMass),
      lean_body_mass_g: optionalGrams(read.leanBodyMass),
      skeletal_muscle_pct: read.skeletalMuscle,
      protein_pct: read.protein,
      subcutaneous_fat_pct: read.subcutaneousFat,
      total_body_water_l: read.bodyWater,
    }
    entries.push({
      labelKey: 'healthDialogs.weight',
      fields: WEIGHT_FIELDS,
      save: override => createWeightEntry({ ...input, override }),
    })
  }
  if (systolic != null && diastolic != null) {
    entries.push({
      labelKey: 'healthDialogs.bloodPressure',
      fields: BLOOD_PRESSURE_FIELDS,
      save: override => createBloodPressure({ measured_at: measuredAt, systolic, diastolic, pulse, override }),
    })
  }
  if (restingHeartRate != null) {
    entries.push({
      labelKey: 'healthDialogs.restingHeartRate',
      fields: ['restingHeartRate'],
      save: override =>
        createRestingHeartRate({ measured_at: measuredAt, resting_heart_rate: restingHeartRate, override }),
    })
  }
  return { errors, entries }
}
