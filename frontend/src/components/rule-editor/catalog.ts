import type { TFunction } from 'i18next'
import type { AutomationRule } from '@/api/types'
import { SPORT_DEFS, sportLabel } from '@/lib/sportTaxonomy'
import { ruleTraitConditionFields } from '@/lib/ruleSportProjection'
import { modifierActionName, modifierLabel, type SportModifierKey } from '@/lib/sportModifiers'
import { RulesApplicableModifierKeys } from '@/lib/generatedRulesApplicableModifiers'
import { RULE_ACTIONS, RULE_FIELDS, type RuleField } from '@/lib/ruleCatalog.generated'
import { isSupportedLanguage, type SupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { localizeString, type LocalizedString } from '@/i18n/localizedString'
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

export const inputClass =
  'border border-neutral-300 dark:border-neutral-700 rounded-lg px-2 py-1.5 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 text-sm focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent'
const READONLY_SYNC_SYSTEM_TYPES = ['electric_sync', 'virtual_sync', 'indoor_sync'] as const

export function isReadonlySyncRule(rule: AutomationRule): boolean {
  return Boolean(
    rule.is_system &&
      rule.system_type &&
      READONLY_SYNC_SYSTEM_TYPES.includes(rule.system_type as (typeof READONLY_SYNC_SYSTEM_TYPES)[number]),
  )
}

export const TRIGGER_LABEL_KEYS: Record<AutomationRule['trigger_event'], string> = {
  on_import: 'ruleEditor.triggers.onImport',
  on_enrichment_complete: 'ruleEditor.triggers.onEnrichmentComplete',
  on_manual_apply: 'ruleEditor.triggers.onManualApply',
  on_gear_usage_update: 'ruleEditor.triggers.onGearUsageUpdate',
}

type Option = { value: string; label: string; labels?: LocalizedString }
export type ConditionField = Omit<RuleField, 'options'> & { options: Option[]; labels?: LocalizedString }
interface ConditionCategory {
  key: string
  fields: ConditionField[]
}
const fields: ConditionField[] = RULE_FIELDS.map(f => {
  const trait = RULE_TRAIT_CONDITION_FIELDS.find(item => item.field === f.field)
  const options =
    trait?.options ??
    (f.field === 'sport_type'
      ? SPORT_OPTIONS
      : f.options.map(value => ({
          value,
          label: f.field === 'source' ? (SOURCE_OPTIONS.find(o => o.value === value)?.label ?? value) : value,
        })))
  return { ...f, labels: trait?.labels, options }
})
export function findFieldDef(field: string) {
  return fields.find(f => f.field === field)
}
export function categoriesForTrigger(trigger: string): ConditionCategory[] {
  const categories = new Map<string, ConditionField[]>()
  for (const field of fields) {
    if (!field.triggers.includes(trigger)) continue
    const list = categories.get(field.category) ?? []
    list.push(field)
    categories.set(field.category, list)
  }
  return Array.from(categories, ([key, fields]) => ({ key, fields }))
}
export function defaultValueForField(field: ConditionField) {
  if (field.inputType === 'bool') return true
  if (field.inputType === 'geofence')
    return { check: 'start', mode: 'inside', shape: 'circle', lat: 51, lon: 10, radius_m: 1000 }
  if (field.inputType === 'sportTupleList') return [{ sport_type: SPORT_OPTIONS[0].value }]
  return field.valueTypes[field.operators[0]] === 'list' ? [] : ''
}
const OP_LABELS: Record<string, string> = {
  eq: '=',
  neq: '≠',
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
  contains_all: 'all',
  not_in: 'notIn',
  is_null: 'isNull',
  is_not_null: 'isNotNull',
}

export function operatorLabel(op: string, t: TFunction, field?: string): string {
  if (field && ['has_sensor_type', 'sensor_device_ids', 'time_of_day'].includes(field)) {
    if (op === 'contains') return t('ruleEditor.operators.any')
    if (op === 'not_contains') return t('ruleEditor.operators.none')
  }
  const label = OP_LABELS[op]
  if (!label) return op
  if (['=', '≠', '>', '<', '>=', '<='].includes(label)) return label
  return t(`ruleEditor.operators.${label}`)
}

export function currentLanguage(language: string): SupportedLanguage {
  const code = language.split('-')[0]
  return isSupportedLanguage(code) ? code : FALLBACK_LANGUAGE
}

export function conditionCategoryLabel(category: ConditionCategory, t: TFunction): string {
  return t(`ruleEditor.conditionCategories.${category.key}`)
}

export function conditionFieldLabel(
  field: ConditionField,
  t: TFunction,
  language: SupportedLanguage,
  trigger?: string,
): string {
  if (field.field === 'tss' && trigger === 'on_import') return t('ruleEditor.deviceTSS')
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
  if (field === 'file_format')
    return option.value === 'manual' ? t('ruleEditor.optionLabels.sources.manual') : option.value.toUpperCase()
  if (field === 'season') return t(`ruleEditor.optionLabels.seasons.${option.value}`)
  if (field === 'weekday') return t(`ruleEditor.optionLabels.weekdays.${option.value}`)
  if (field === 'month') return t(`ruleEditor.optionLabels.months.${option.value}`)
  if (field === 'visibility') return t(`ruleEditor.optionLabels.visibility.${option.value}`)
  if (field === 'intensity') return t(`ruleEditor.optionLabels.intensity.${option.value}`)
  if (field === 'weather_condition') return t(`ruleEditor.optionLabels.weather.${option.value}`)
  if (field === 'time_of_day') return t(`ruleEditor.optionLabels.timeOfDay.${option.value}`)
  if (field === 'has_sensor_type') return t(`ruleEditor.optionLabels.sensorTypes.${option.value}`)
  if (field === 'swim_stroke') return t(`ruleEditor.optionLabels.swimStrokes.${option.value}`)
  return option.label
}

const MODIFIER_ACTION_TYPES = RulesApplicableModifierKeys.map(key => ({
  value: modifierActionName(key),
  modifierKey: key,
}))

const ACTION_TYPES = [
  { value: 'set_gear', labelKey: 'ruleEditor.actionTypes.setGear' },
  { value: 'add_tag', labelKey: 'ruleEditor.actionTypes.addTag' },
  { value: 'remove_tag', labelKey: 'ruleEditor.actionTypes.removeTag' },
  { value: 'set_visibility', labelKey: 'ruleEditor.actionTypes.setVisibility' },
  { value: 'set_sport_type', labelKey: 'ruleEditor.actionTypes.setSportType' },
  ...MODIFIER_ACTION_TYPES,
  { value: 'notify', labelKey: 'automationRules.summary.actions.notify' },
  { value: 'webhook', labelKey: 'automationRules.summary.actions.webhook' },
  { value: 'set_field', labelKey: 'automationRules.summary.actions.set_field' },
  { value: 'prepend_title', labelKey: 'automationRules.summary.actions.prepend_title' },
  { value: 'append_title', labelKey: 'automationRules.summary.actions.append_title' },
  { value: 'set_description', labelKey: 'automationRules.summary.actions.set_description' },
  { value: 'set_name', labelKey: 'ruleEditor.actionTypes.setName' },
  { value: 'set_intensity', labelKey: 'ruleEditor.actionTypes.setIntensity' },
  { value: 'set_counting', labelKey: 'automationRules.summary.actions.set_counting' },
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

export function availableActions(trigger: string) {
  return ACTION_TYPES.filter(a => actionAllowed(a.value, trigger))
}
export function actionAllowed(action: string, trigger: string) {
  const key = SET_FIELD_ACTION_TO_FIELD[action] ? 'set_field' : action
  return RULE_ACTIONS.some(def => def.action === key && def.triggers.includes(trigger))
}
// Frontend-only action types that map to the generic set_field backend action.
// This lets us show dedicated dropdowns in the UI while storing canonical JSON.
export const SET_FIELD_ACTION_TO_FIELD: Record<string, string> = {
  set_hide_map: 'hide_map',
}
