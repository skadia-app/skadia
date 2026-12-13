import { SPORT_DEFS, sportLabel } from '@/lib/sportTaxonomy'
import { ruleTraitConditionFields } from '@/lib/ruleSportProjection'
import { type LocalizedString, localizeString } from '@/i18n/localizedString'
import { RulesApplicableModifierKeys } from '@/lib/generatedRulesApplicableModifiers'
import { GEAR_RULE_CONDITION_CATEGORY } from '@/lib/ruleGearProjection'
import { RULE_TUPLE_SPORT_OPTIONS } from './sport'
import type { TFunction } from 'i18next'
import { type SupportedLanguage, isSupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { modifierLabel, type SportModifierKey, modifierActionName } from '@/lib/sportModifiers'

// ---------------------------------------------------------------------------
// Constants
// ---------------------------------------------------------------------------

const SPORT_OPTIONS = SPORT_DEFS.map(d => ({
  value: d.sportType,
  label: d.label,
  category: d.categoryKey,
}))

const RULE_TRAIT_CONDITION_FIELDS = ruleTraitConditionFields()
export const RULE_TRAIT_CONDITION_FIELD_KEYS = new Set(RULE_TRAIT_CONDITION_FIELDS.map(field => field.field))

const SOURCE_OPTIONS = [
  { value: 'garmin', label: 'Garmin' },
  { value: 'wahoo', label: 'Wahoo' },
  { value: 'strava', label: 'Strava' },
  { value: 'komoot', label: 'Komoot' },
  { value: 'endomondo', label: 'Endomondo' },
  { value: 'osmtracker', label: 'OSMTracker' },
  { value: 'manual', label: 'manual' },
]

const SEASON_OPTIONS = [
  { value: 'spring', label: 'spring' },
  { value: 'summer', label: 'summer' },
  { value: 'autumn', label: 'autumn' },
  { value: 'winter', label: 'winter' },
]

const WEEKDAY_OPTIONS = [
  { value: '1', label: 'Mo' },
  { value: '2', label: 'Di' },
  { value: '3', label: 'Mi' },
  { value: '4', label: 'Do' },
  { value: '5', label: 'Fr' },
  { value: '6', label: 'Sa' },
  { value: '0', label: 'So' },
]

export const VISIBILITY_OPTIONS = [
  { value: 'private', label: 'private' },
  { value: 'bekannte', label: 'bekannte' },
  { value: 'instanz', label: 'instanz' },
  { value: 'federation', label: 'Federation' },
  { value: 'public', label: 'public' },
]

// Field definitions: each entry tells the editor how to render the value input
export interface ConditionField {
  field: string
  label: string
  labels?: LocalizedString
  inputType: 'number' | 'text' | 'bool' | 'enum' | 'tag' | 'segment' | 'geofence' | 'sportTupleList'
  unit?: RuleUnit
  options?: { value: string; label: string }[]
  /** Override available operators for this specific field */
  operators?: string[]
}

export type RuleUnit =
  | 'seconds'
  | 'distance'
  | 'length'
  | 'speed'
  | 'pace'
  | 'temperature'
  | 'percent'
  | 'degrees'
  | 'bpm'
  | 'rpm'
  | 'watts'

interface ConditionCategory {
  key: string
  label: string
  fields: ConditionField[]
}

const MONTH_OPTIONS = [
  { value: '1', label: '1' },
  { value: '2', label: '2' },
  { value: '3', label: '3' },
  { value: '4', label: '4' },
  { value: '5', label: '5' },
  { value: '6', label: '6' },
  { value: '7', label: '7' },
  { value: '8', label: '8' },
  { value: '9', label: '9' },
  { value: '10', label: '10' },
  { value: '11', label: '11' },
  { value: '12', label: '12' },
]
export const INTENSITY_OPTIONS = [
  { value: 'locker', label: 'locker' },
  { value: 'moderat', label: 'moderat' },
  { value: 'intensiv', label: 'intensiv' },
]
const TIME_OF_DAY_OPTIONS = [
  { value: 'nacht', label: 'nacht' },
  { value: 'frueh', label: 'frueh' },
  { value: 'morgen', label: 'morgen' },
  { value: 'mittag', label: 'mittag' },
  { value: 'nachmittag', label: 'nachmittag' },
  { value: 'abend', label: 'abend' },
]

export const CONDITION_CATEGORIES: ConditionCategory[] = [
  { key: 'title', label: 'title', fields: [{ field: 'title', label: 'title', inputType: 'text' }] },
  {
    key: 'description',
    label: 'description',
    fields: [{ field: 'description', label: 'description', inputType: 'text' }],
  },
  {
    key: 'sport',
    label: 'sport',
    fields: [
      { field: 'sport_type', label: 'sport_type', inputType: 'enum', options: SPORT_OPTIONS },
      { field: 'sport_tuple', label: 'sport_tuple', inputType: 'sportTupleList', operators: ['in'] },
    ],
  },
  {
    key: 'taxonomy',
    label: 'taxonomy',
    fields: RULE_TRAIT_CONDITION_FIELDS.map(field => ({
      field: field.field,
      label: field.label,
      labels: field.labels,
      inputType: 'enum',
      options: field.options.map(option => ({ ...option, label: option.value })),
      operators: ['in'],
    })),
  },
  {
    key: 'modifiers',
    label: 'Modifier',
    fields: RulesApplicableModifierKeys.map(key => ({
      field: key,
      label: key,
      inputType: 'bool',
    })),
  },
  {
    key: 'activity',
    label: 'activity',
    fields: [
      { field: 'source', label: 'source', inputType: 'enum', options: SOURCE_OPTIONS },
      { field: 'intensity', label: 'intensity', inputType: 'enum', options: INTENSITY_OPTIONS },
      { field: 'has_gps', label: 'has_gps', inputType: 'bool' },
      { field: 'detected_lap_count', label: 'detected_lap_count', inputType: 'number' },
    ],
  },
  {
    key: 'time',
    label: 'time',
    fields: [
      { field: 'elapsed_time_s', label: 'elapsed_time_s', inputType: 'number', unit: 'seconds' },
      { field: 'moving_time_s', label: 'moving_time_s', inputType: 'number', unit: 'seconds' },
      { field: 'weekday', label: 'weekday', inputType: 'enum', options: WEEKDAY_OPTIONS },
      { field: 'month', label: 'month', inputType: 'enum', options: MONTH_OPTIONS },
      { field: 'season', label: 'season', inputType: 'enum', options: SEASON_OPTIONS },
      { field: 'time_of_day', label: 'time_of_day', inputType: 'enum', options: TIME_OF_DAY_OPTIONS },
      { field: 'sun_elevation', label: 'sun_elevation', inputType: 'number', unit: 'degrees' },
    ],
  },
  {
    key: 'distance',
    label: 'distance',
    fields: [
      { field: 'distance_m', label: 'distance_m', inputType: 'number', unit: 'distance' },
      { field: 'start_end_distance_m', label: 'start_end_distance_m', inputType: 'number', unit: 'distance' },
    ],
  },
  {
    key: 'speed',
    label: 'speed',
    fields: [
      { field: 'avg_speed_ms', label: 'avg_speed_ms', inputType: 'number', unit: 'speed' },
      { field: 'max_speed_ms', label: 'max_speed_ms', inputType: 'number', unit: 'speed' },
      { field: 'min_speed_ms', label: 'min_speed_ms', inputType: 'number', unit: 'speed' },
    ],
  },
  {
    key: 'pace',
    label: 'pace',
    fields: [
      { field: 'avg_pace_min_km', label: 'avg_pace_min_km', inputType: 'number', unit: 'pace' },
      { field: 'min_pace_min_km', label: 'min_pace_min_km', inputType: 'number', unit: 'pace' },
      { field: 'max_pace_min_km', label: 'max_pace_min_km', inputType: 'number', unit: 'pace' },
    ],
  },
  {
    key: 'elevation',
    label: 'elevation',
    fields: [
      { field: 'elevation_gain_m', label: 'elevation_gain_m', inputType: 'number', unit: 'length' },
      { field: 'elevation_loss_m', label: 'elevation_loss_m', inputType: 'number', unit: 'length' },
      { field: 'max_elevation_m', label: 'max_elevation_m', inputType: 'number', unit: 'length' },
      { field: 'min_elevation_m', label: 'min_elevation_m', inputType: 'number', unit: 'length' },
      { field: 'climb_count', label: 'climb_count', inputType: 'number' },
      { field: 'climb_category_max', label: 'climb_category_max', inputType: 'number' },
    ],
  },
  {
    key: 'heartrate',
    label: 'heartrate',
    fields: [
      { field: 'avg_heart_rate', label: 'avg_heart_rate', inputType: 'number', unit: 'bpm' },
      { field: 'max_heart_rate', label: 'max_heart_rate', inputType: 'number', unit: 'bpm' },
      { field: 'min_heart_rate', label: 'min_heart_rate', inputType: 'number', unit: 'bpm' },
    ],
  },
  {
    key: 'cadence',
    label: 'cadence',
    fields: [
      { field: 'avg_cadence', label: 'avg_cadence', inputType: 'number', unit: 'rpm' },
      { field: 'max_cadence', label: 'max_cadence', inputType: 'number', unit: 'rpm' },
    ],
  },
  {
    key: 'power',
    label: 'power',
    fields: [
      { field: 'avg_power_w', label: 'avg_power_w', inputType: 'number', unit: 'watts' },
      { field: 'max_power_w', label: 'max_power_w', inputType: 'number', unit: 'watts' },
      { field: 'min_power_w', label: 'min_power_w', inputType: 'number', unit: 'watts' },
      { field: 'normalized_power_w', label: 'normalized_power_w', inputType: 'number', unit: 'watts' },
      { field: 'tss', label: 'TSS', inputType: 'number' },
      { field: 'trimp', label: 'TRIMP', inputType: 'number' },
    ],
  },
  {
    key: 'sensor_temp',
    label: 'sensor_temp',
    fields: [
      { field: 'avg_temperature_c', label: 'avg_temperature_c', inputType: 'number', unit: 'temperature' },
      { field: 'min_temperature_c', label: 'min_temperature_c', inputType: 'number', unit: 'temperature' },
      { field: 'max_temperature_c', label: 'max_temperature_c', inputType: 'number', unit: 'temperature' },
    ],
  },
  {
    key: 'weather',
    label: 'weather',
    fields: [
      { field: 'weather_temp_c', label: 'weather_temp_c', inputType: 'number', unit: 'temperature' },
      { field: 'weather_temp_min_c', label: 'weather_temp_min_c', inputType: 'number', unit: 'temperature' },
      { field: 'weather_temp_max_c', label: 'weather_temp_max_c', inputType: 'number', unit: 'temperature' },
      { field: 'weather_condition', label: 'weather_condition', inputType: 'text' },
      { field: 'weather_humidity', label: 'weather_humidity', inputType: 'number', unit: 'percent' },
      { field: 'weather_wind_speed_ms', label: 'weather_wind_speed_ms', inputType: 'number', unit: 'speed' },
      { field: 'weather_wind_gusts_ms', label: 'weather_wind_gusts_ms', inputType: 'number', unit: 'speed' },
    ],
  },
  {
    key: 'location',
    label: 'location',
    fields: [
      { field: 'start_city', label: 'start_city', inputType: 'text' },
      { field: 'start_state', label: 'start_state', inputType: 'text' },
      { field: 'start_country', label: 'start_country', inputType: 'text' },
      { field: 'start_country_code', label: 'start_country_code', inputType: 'text' },
      { field: 'end_city', label: 'end_city', inputType: 'text' },
      { field: 'geofence', label: 'Geofence', inputType: 'geofence' },
    ],
  },
  GEAR_RULE_CONDITION_CATEGORY,
  { key: 'tags', label: 'Tags', fields: [{ field: 'has_tag', label: 'has_tag', inputType: 'tag' }] },
  { key: 'media', label: 'media', fields: [{ field: 'photo_count', label: 'photo_count', inputType: 'number' }] },
  {
    key: 'visibility',
    label: 'visibility',
    fields: [
      { field: 'visibility', label: 'visibility', inputType: 'enum', options: VISIBILITY_OPTIONS },
      { field: 'hide_map', label: 'hide_map', inputType: 'bool' },
    ],
  },
  {
    key: 'lift',
    label: 'Lift',
    fields: [
      { field: 'has_lift', label: 'has_lift', inputType: 'bool' },
      { field: 'lift_count', label: 'lift_count', inputType: 'number' },
      { field: 'lift_ascent_m', label: 'lift_ascent_m', inputType: 'number', unit: 'length' },
      { field: 'lift_descent_m', label: 'lift_descent_m', inputType: 'number', unit: 'length' },
      { field: 'lift_distance_m', label: 'lift_distance_m', inputType: 'number', unit: 'distance' },
      { field: 'lift_duration_s', label: 'lift_duration_s', inputType: 'number', unit: 'seconds' },
      { field: 'net_ascent_m', label: 'net_ascent_m', inputType: 'number', unit: 'length' },
      { field: 'net_descent_m', label: 'net_descent_m', inputType: 'number', unit: 'length' },
      { field: 'net_distance_m', label: 'net_distance_m', inputType: 'number', unit: 'distance' },
    ],
  },
  {
    key: 'segments',
    label: 'segments',
    fields: [
      { field: 'has_segment_effort', label: 'has_segment_effort', inputType: 'segment' },
      { field: 'segment_effort_rank', label: 'segment_effort_rank', inputType: 'segment' },
      { field: 'segment_effort_time_s', label: 'segment_effort_time_s', inputType: 'segment' },
    ],
  },
  {
    key: 'device',
    label: 'device',
    fields: [
      {
        field: 'recording_device_id',
        label: 'recording_device_id',
        inputType: 'enum',
        options: [], // dynamically filled via devices query in RuleEditor
      },
      { field: 'recording_device_product_name', label: 'recording_device_product_name', inputType: 'text' },
      { field: 'recording_device_manufacturer', label: 'recording_device_manufacturer', inputType: 'text' },
      {
        field: 'has_sensor_type',
        label: 'has_sensor_type',
        inputType: 'enum',
        options: [
          { value: 'heart_rate', label: 'heart_rate' },
          { value: 'bike_power', label: 'bike_power' },
          { value: 'bike_cadence', label: 'bike_cadence' },
          { value: 'bike_speed', label: 'bike_speed' },
          { value: 'bike_speed_cadence', label: 'bike_speed_cadence' },
          { value: 'stride_speed_distance', label: 'stride_speed_distance' },
          { value: 'bike_radar', label: 'bike_radar' },
          { value: 'shifting', label: 'shifting' },
          { value: 'env_sensor', label: 'env_sensor' },
          { value: 'muscle_oxygen', label: 'muscle_oxygen' },
        ],
        operators: ['contains', 'not_contains'],
      },
      {
        field: 'sensor_device_ids',
        label: 'sensor_device_ids',
        inputType: 'enum',
        options: [], // dynamically filled via devices query in RuleEditor
        operators: ['contains'],
      },
    ],
  },
  {
    key: 'enrichment',
    label: 'Enrichment',
    fields: [
      { field: 'has_summit', label: 'has_summit', inputType: 'bool' },
      { field: 'summit_count', label: 'summit_count', inputType: 'number' },
      { field: 'has_pass', label: 'has_pass', inputType: 'bool' },
      { field: 'border_crossing_count', label: 'border_crossing_count', inputType: 'number' },
      { field: 'has_gastronomy_stop', label: 'has_gastronomy_stop', inputType: 'bool' },
      { field: 'stop_count', label: 'stop_count', inputType: 'number' },
      { field: 'commute_detected', label: 'commute_detected', inputType: 'bool' },
      { field: 'has_structured_intervals', label: 'has_structured_intervals', inputType: 'bool' },
      { field: 'interval_count', label: 'interval_count', inputType: 'number' },
      { field: 'has_hc_climb', label: 'has_hc_climb', inputType: 'bool' },
    ],
  },
  {
    key: 'surface',
    label: 'surface',
    fields: [
      { field: 'surface_paved_pct', label: 'surface_paved_pct', inputType: 'number', unit: 'percent' },
      { field: 'surface_gravel_pct', label: 'surface_gravel_pct', inputType: 'number', unit: 'percent' },
      { field: 'surface_trail_pct', label: 'surface_trail_pct', inputType: 'number', unit: 'percent' },
      { field: 'surface_unknown_pct', label: 'surface_unknown_pct', inputType: 'number', unit: 'percent' },
    ],
  },
  {
    key: 'swimming',
    label: 'swimming',
    fields: [
      {
        field: 'swim_stroke',
        label: 'swim_stroke',
        inputType: 'enum',
        options: [
          { value: 'freestyle', label: 'freestyle' },
          { value: 'backstroke', label: 'backstroke' },
          { value: 'breaststroke', label: 'breaststroke' },
          { value: 'butterfly', label: 'butterfly' },
          { value: 'mixed', label: 'mixed' },
        ],
      },
      { field: 'pool_length_m', label: 'pool_length_m', inputType: 'number', unit: 'length' },
      { field: 'num_active_lengths', label: 'num_active_lengths', inputType: 'number' },
    ],
  },
  {
    key: 'diving',
    label: 'diving',
    fields: [
      { field: 'max_depth_m', label: 'max_depth_m', inputType: 'number', unit: 'length' },
      { field: 'avg_depth_m', label: 'avg_depth_m', inputType: 'number', unit: 'length' },
      { field: 'end_cns_pct', label: 'End-CNS', inputType: 'number', unit: 'percent' },
    ],
  },
  {
    key: 'mtb',
    label: 'MTB',
    fields: [
      { field: 'jump_count', label: 'jump_count', inputType: 'number' },
      { field: 'total_grit', label: 'Grit (Garmin)', inputType: 'number' },
      { field: 'avg_flow', label: 'Flow (Garmin)', inputType: 'number' },
    ],
  },
  {
    key: 'ebike',
    label: 'E-Bike',
    fields: [
      { field: 'avg_lev_motor_power_w', label: 'avg_lev_motor_power_w', inputType: 'number', unit: 'watts' },
      {
        field: 'lev_battery_consumption_pct',
        label: 'lev_battery_consumption_pct',
        inputType: 'number',
        unit: 'percent',
      },
    ],
  },
  {
    key: 'multisport',
    label: 'Multisport',
    fields: [
      { field: 'is_multisport_child', label: 'is_multisport_child', inputType: 'bool' },
      { field: 'is_multisport_parent', label: 'is_multisport_parent', inputType: 'bool' },
    ],
  },
  {
    key: 'training',
    label: 'training',
    fields: [
      { field: 'aerobic_training_effect', label: 'aerobic_training_effect', inputType: 'number' },
      { field: 'anaerobic_training_effect', label: 'anaerobic_training_effect', inputType: 'number' },
      { field: 'aerobic_decoupling', label: 'Aerobic Decoupling', inputType: 'number', unit: 'percent' },
      { field: 'variability_index', label: 'Variability Index', inputType: 'number' },
      { field: 'efficiency_factor', label: 'Efficiency Factor', inputType: 'number' },
      { field: 'intensity_factor', label: 'Intensity Factor', inputType: 'number' },
      { field: 'workout_rpe', label: 'workout_rpe', inputType: 'number' },
      { field: 'workout_feel', label: 'workout_feel', inputType: 'number' },
    ],
  },
]

// Internal-only fields not shown in category dropdown
const INTERNAL_FIELDS: ConditionField[] = []

// Flat lookup: find a ConditionField by its field name
const ALL_CONDITION_FIELDS: ConditionField[] = [...CONDITION_CATEGORIES.flatMap(c => c.fields), ...INTERNAL_FIELDS]

export function findFieldDef(field: string): ConditionField | undefined {
  return ALL_CONDITION_FIELDS.find(f => f.field === field)
}

export function findCategory(field: string): ConditionCategory | undefined {
  return CONDITION_CATEGORIES.find(cat => cat.fields.some(f => f.field === field))
}

// Operators per input type
export function opsForField(cf: ConditionField): string[] {
  // Field-level override takes precedence
  if (cf.operators && cf.operators.length > 0) return cf.operators
  switch (cf.inputType) {
    case 'bool':
      return ['eq']
    case 'enum':
      return ['eq', 'neq', 'in']
    case 'text':
      return ['eq', 'neq', 'contains', 'not_contains', 'starts_with', 'ends_with']
    case 'number':
      return ['gt', 'lt', 'gte', 'lte', 'eq', 'between']
    case 'tag':
      return ['eq', 'neq']
    case 'segment':
      return ['eq']
    case 'geofence':
      return ['eq']
    case 'sportTupleList':
      return ['in']
  }
}

export function defaultValueForField(field: ConditionField): unknown {
  if (field.inputType === 'bool') return true
  if (field.inputType === 'sportTupleList') return [{ sport_type: RULE_TUPLE_SPORT_OPTIONS[0]?.value ?? 'running' }]
  if (field.inputType === 'enum' && field.operators?.[0] === 'in')
    return field.options?.[0]?.value ? [field.options[0].value] : []
  return ''
}

const OP_LABELS: Record<string, string> = {
  eq: '=',
  neq: '!=',
  gt: '>',
  lt: '<',
  gte: '>=',
  lte: '<=',
  contains: 'contains',
  not_contains: 'notContains',
  starts_with: 'startsWith',
  ends_with: 'endsWith',
  in: 'in',
  between: 'between',
}

export function operatorLabel(op: string, t: TFunction): string {
  const label = OP_LABELS[op]
  if (!label) return op
  if (['=', '!=', '>', '<', '>=', '<='].includes(label)) return label
  return t(`ruleEditor.operators.${label}`)
}

export function currentLanguage(language: string): SupportedLanguage {
  const code = language.split('-')[0]
  return isSupportedLanguage(code) ? code : FALLBACK_LANGUAGE
}

export function conditionCategoryLabel(category: ConditionCategory, t: TFunction): string {
  return t(`ruleEditor.conditionCategories.${category.key}`)
}

export function conditionFieldLabel(field: ConditionField, t: TFunction, language: SupportedLanguage): string {
  if ((RulesApplicableModifierKeys as readonly string[]).includes(field.field)) {
    return modifierLabel(field.field as SportModifierKey, language)
  }
  if (RULE_TRAIT_CONDITION_FIELD_KEYS.has(field.field) && field.labels) {
    return localizeString(field.labels, language)
  }
  return t(`automationRules.summary.fields.${field.field}`)
}

export function optionLabel(
  field: string,
  option: { value: string; label: string; labels?: LocalizedString },
  t: TFunction,
  language: SupportedLanguage,
): string {
  if (field === 'sport_type') return sportLabel(option.value, null, { language })
  if (RULE_TRAIT_CONDITION_FIELD_KEYS.has(field)) {
    return localizeString(option.labels, language) || option.label
  }
  if (field === 'source') return option.value === 'manual' ? t('ruleEditor.optionLabels.sources.manual') : option.label
  if (field === 'season') return t(`ruleEditor.optionLabels.seasons.${option.value}`)
  if (field === 'weekday') return t(`ruleEditor.optionLabels.weekdays.${option.value}`)
  if (field === 'month') return t(`ruleEditor.optionLabels.months.${option.value}`)
  if (field === 'visibility') return t(`ruleEditor.optionLabels.visibility.${option.value}`)
  if (field === 'intensity') return t(`ruleEditor.optionLabels.intensity.${option.value}`)
  if (field === 'time_of_day') return t(`ruleEditor.optionLabels.timeOfDay.${option.value}`)
  if (field === 'has_sensor_type') return t(`ruleEditor.optionLabels.sensorTypes.${option.value}`)
  if (field === 'swim_stroke') return t(`ruleEditor.optionLabels.swimStrokes.${option.value}`)
  return option.label
}

const MODIFIER_ACTION_TYPES = RulesApplicableModifierKeys.map(key => ({
  value: modifierActionName(key),
  modifierKey: key,
}))

export const ACTION_TYPES = [
  { value: 'set_gear', labelKey: 'ruleEditor.actionTypes.setGear' },
  { value: 'add_tag', labelKey: 'ruleEditor.actionTypes.addTag' },
  { value: 'remove_tag', labelKey: 'ruleEditor.actionTypes.removeTag' },
  { value: 'set_visibility', labelKey: 'ruleEditor.actionTypes.setVisibility' },
  { value: 'set_sport_type', labelKey: 'ruleEditor.actionTypes.setSportType' },
  ...MODIFIER_ACTION_TYPES,
  { value: 'set_name', labelKey: 'ruleEditor.actionTypes.setName' },
  { value: 'set_intensity', labelKey: 'ruleEditor.actionTypes.setIntensity' },
  { value: 'set_exclude_from_stats', labelKey: 'ruleEditor.actionTypes.setExcludeFromStats' },
  { value: 'set_exclude_from_heatmap', labelKey: 'ruleEditor.actionTypes.setExcludeFromHeatmap' },
  { value: 'set_hide_map', labelKey: 'ruleEditor.actionTypes.setHideMap' },
  { value: 'run_task', labelKey: 'ruleEditor.actionTypes.runTask' },
]

export function actionTypeLabel(
  action: (typeof ACTION_TYPES)[number] | undefined,
  t: TFunction,
  language: SupportedLanguage,
): string {
  if (!action) return ''
  if ('modifierKey' in action)
    return t('ruleEditor.actionTypes.setModifier', { label: modifierLabel(action.modifierKey, language) })
  return t(action.labelKey)
}

export function actionLabelByValue(value: string, t: TFunction, language: SupportedLanguage): string {
  return (
    actionTypeLabel(
      ACTION_TYPES.find(action => action.value === value),
      t,
      language,
    ) || value
  )
}

export const inputClass =
  'border border-neutral-300 dark:border-neutral-700 rounded-lg px-2 py-1.5 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 text-sm focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent'
