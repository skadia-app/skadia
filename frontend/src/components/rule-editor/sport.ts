import type { RuleCondition, RuleConditionGroup } from '@/api/types'
import { getSportDef, normalizeSportTuple } from '@/lib/sportTaxonomy'
import { ruleModifierControlsForTuple, ruleTupleOptions } from '@/lib/ruleSportProjection'
import { modifierActionName, modifierActionParam, modifierTSField, type SportModifierKey } from '@/lib/sportModifiers'
import { RulesApplicableModifierKeys } from '@/lib/generatedRulesApplicableModifiers'
const RULE_TUPLE_OPTIONS = ruleTupleOptions()
export const RULE_TUPLE_SPORT_OPTIONS = Array.from(
  new Map(
    RULE_TUPLE_OPTIONS.map(opt => {
      const parent = RULE_TUPLE_OPTIONS.find(candidate => candidate.sportType === opt.sportType && !candidate.subType)
      return [
        opt.sportType,
        { value: opt.sportType, label: parent?.label ?? getSportDef(opt.sportType)?.label ?? opt.sportType },
      ]
    }),
  ).values(),
)

export function ruleTupleSubTypeOptions(sportType: string) {
  return RULE_TUPLE_OPTIONS.filter(opt => opt.sportType === sportType && opt.subType)
}

export function ruleTupleHasParentOption(sportType: string) {
  return RULE_TUPLE_OPTIONS.some(opt => opt.sportType === sportType && !opt.subType)
}

export type ModifierChoice = '' | 'true' | 'false'

const LEGACY_SPORT_TUPLE_ANCHOR_FIELDS = new Set(['sport_type', 'sub_type'])
export const RULE_TUPLE_MODIFIER_KEYS = RulesApplicableModifierKeys as SportModifierKey[]
const LEGACY_SPORT_TUPLE_FIELDS = new Set(['sport_type', 'sub_type', ...RULE_TUPLE_MODIFIER_KEYS])
const CANONICAL_SPORT_TUPLE_FIELDS = new Set(['sport_tuple'])

function canUseSportTupleControl(conditions: RuleCondition[], groupLogic: RuleConditionGroup['logic'] = 'and') {
  const canonicalTupleConditions = conditions.filter(c => c.field === 'sport_tuple')
  if (canonicalTupleConditions.length > 0) {
    return canonicalTupleConditions.length === 1 && ['in', 'not_in'].includes(canonicalTupleConditions[0].op)
  }
  if (groupLogic !== 'and') return false
  const tupleConditions = conditions.filter(c => LEGACY_SPORT_TUPLE_FIELDS.has(c.field))
  const sportConditions = tupleConditions.filter(c => c.field === 'sport_type')
  if (sportConditions.length !== 1) return false
  const sportCondition = sportConditions[0]
  if (!sportCondition || String(sportCondition.value ?? '') === '') return false
  if (!tupleConditions.some(c => LEGACY_SPORT_TUPLE_ANCHOR_FIELDS.has(c.field))) return false
  if (new Set(tupleConditions.map(c => c.field)).size !== tupleConditions.length) return false
  return tupleConditions.every(c => String(c.op ?? 'eq').toLowerCase() === 'eq')
}

export function sportTupleControlFields(
  conditions: RuleCondition[],
  groupLogic: RuleConditionGroup['logic'] = 'and',
): Set<string> {
  if (!canUseSportTupleControl(conditions, groupLogic)) return new Set()
  if (conditions.some(c => c.field === 'sport_tuple')) return CANONICAL_SPORT_TUPLE_FIELDS
  return LEGACY_SPORT_TUPLE_FIELDS
}

export function firstSelectableSubType(sportType: string): string {
  if (ruleTupleHasParentOption(sportType)) return ''
  return ruleTupleSubTypeOptions(sportType)[0]?.subType ?? ''
}

export type RuleTupleModifierKey = SportModifierKey
export type SportTupleListRow = {
  sport_type: string
  sub_type?: string
} & Partial<Record<RuleTupleModifierKey, boolean>>

export const ACTION_MODIFIER_PARAM_BY_KEY = Object.fromEntries(
  RulesApplicableModifierKeys.map(key => [key, modifierActionParam(key)]),
) as Record<RuleTupleModifierKey, string>
const MODIFIER_KEY_BY_ACTION = new Map(RulesApplicableModifierKeys.map(key => [modifierActionName(key), key]))

export function modifierKeyForAction(action: string): SportModifierKey | undefined {
  return MODIFIER_KEY_BY_ACTION.get(action)
}

export function tupleModifierChoice(row: SportTupleListRow, key: RuleTupleModifierKey): ModifierChoice {
  return row[key] === true ? 'true' : row[key] === false ? 'false' : ''
}

export function patchTupleModifier(
  row: SportTupleListRow,
  key: RuleTupleModifierKey,
  value: ModifierChoice,
): SportTupleListRow {
  const next = { ...row }
  if (value === '') {
    delete next[key]
  } else {
    next[key] = value === 'true'
  }
  return next
}

export function sanitizeTupleRow(row: SportTupleListRow, surface: 'condition' | 'action'): SportTupleListRow {
  const controls = ruleModifierControlsForTuple(row.sport_type, row.sub_type ?? '')
  const applicable = new Set(
    controls
      .filter(control => (surface === 'condition' ? control.conditionApplicable : control.actionApplicable))
      .map(control => control.key),
  )
  const next = { ...row }
  for (const key of RULE_TUPLE_MODIFIER_KEYS) {
    if (!applicable.has(key)) delete next[key]
  }
  return next
}

export function tupleDefaultModifier(
  sportType: string,
  subType: string,
  key: RuleTupleModifierKey,
): boolean | undefined {
  const tuple = normalizeSportTuple(sportType, subType || null)
  return tuple.modifiers[modifierTSField(key) as keyof typeof tuple.modifiers]
}

export function modifierChoiceFromActionParams(
  params: Record<string, any>,
  sportType: string,
  subType: string,
  key: RuleTupleModifierKey,
): ModifierChoice {
  const paramKey = ACTION_MODIFIER_PARAM_BY_KEY[key]
  const explicit = params[paramKey]
  const value = explicit === true || explicit === false ? explicit : tupleDefaultModifier(sportType, subType, key)
  return value === true ? 'true' : value === false ? 'false' : ''
}

export function patchActionModifier(params: Record<string, any>, key: RuleTupleModifierKey, value: ModifierChoice) {
  const paramKey = ACTION_MODIFIER_PARAM_BY_KEY[key]
  const next = { ...params }
  if (value === '') {
    delete next[paramKey]
  } else {
    next[paramKey] = value === 'true'
  }
  return next
}

export function sanitizeSportActionParams(params: Record<string, any>): Record<string, any> {
  const tuple = normalizeSportTuple(
    String(params.sport_type ?? ''),
    params.sub_type == null ? null : String(params.sub_type),
  )
  const sportType = tuple.sportType
  const subType = tuple.subType && tuple.subType !== 'generic' ? tuple.subType : ''
  const controls = ruleModifierControlsForTuple(sportType, subType)
  const applicable = new Set(controls.filter(control => control.actionApplicable).map(control => control.key))
  const next: Record<string, any> = {
    ...params,
    sport_type: sportType,
    sub_type: subType,
  }
  for (const key of RULE_TUPLE_MODIFIER_KEYS) {
    if (!applicable.has(key)) delete next[ACTION_MODIFIER_PARAM_BY_KEY[key]]
  }
  return next
}

function normalizeTupleRow(row: SportTupleListRow): SportTupleListRow {
  const tuple = normalizeSportTuple(row.sport_type, row.sub_type == null ? null : row.sub_type)
  return {
    ...row,
    sport_type: tuple.sportType,
    sub_type: tuple.subType && tuple.subType !== 'generic' ? tuple.subType : undefined,
  }
}

export function sportTupleRowsFromConditions(conditions: RuleCondition[]): SportTupleListRow[] {
  const sportTuple = conditions.find(c => c.field === 'sport_tuple')
  if (sportTuple) {
    const rows = Array.isArray(sportTuple.value) ? sportTuple.value : []
    return rows
      .filter(row => row && typeof row.sport_type === 'string')
      .map(row => normalizeTupleRow(row as SportTupleListRow))
  }
  const sport = conditions.find(c => c.field === 'sport_type')
  const sub = conditions.find(c => c.field === 'sub_type')
  const tuple = normalizeSportTuple(String(sport?.value ?? ''), sub?.value == null ? null : String(sub.value))
  const row: SportTupleListRow = {
    sport_type: tuple.sportType,
    sub_type: tuple.subType && tuple.subType !== 'generic' ? tuple.subType : undefined,
  }
  for (const key of RULE_TUPLE_MODIFIER_KEYS) {
    const value = tuple.modifiers[modifierTSField(key) as keyof typeof tuple.modifiers]
    if (value !== undefined) row[key] = value
  }
  for (const key of RULE_TUPLE_MODIFIER_KEYS) {
    const condition = conditions.find(c => c.field === key)
    if (condition?.value === true) row[key] = true
    if (condition?.value === false) row[key] = false
  }
  return [row]
}

export function replaceSportTupleConditions(conditions: RuleCondition[], rows: SportTupleListRow[]): RuleCondition[] {
  const replacedFields = conditions.some(c => c.field === 'sport_tuple')
    ? CANONICAL_SPORT_TUPLE_FIELDS
    : LEGACY_SPORT_TUPLE_FIELDS
  const rest = conditions.filter(c => !replacedFields.has(c.field))
  const value = rows.map(row => {
    const normalized = normalizeTupleRow(row)
    const out: Record<string, any> = { sport_type: normalized.sport_type }
    if (normalized.sub_type) out.sub_type = normalized.sub_type
    for (const key of RULE_TUPLE_MODIFIER_KEYS) {
      if (normalized[key] !== undefined) out[key] = normalized[key]
    }
    return out
  })
  const op = conditions.find(c => c.field === 'sport_tuple')?.op ?? 'in'
  return [{ field: 'sport_tuple', op, value }, ...rest]
}

function tupleStableKey(row: SportTupleListRow): string {
  const normalized = normalizeTupleRow(row)
  const modifiers = RULE_TUPLE_MODIFIER_KEYS.filter(key => normalized[key] !== undefined)
    .map(key => `${key}=${normalized[key]}`)
    .join('|')
  return [normalized.sport_type, normalized.sub_type ?? '', modifiers].join(':')
}

export function findDuplicateSportTupleGroup(groups: RuleConditionGroup[]): number | null {
  for (let i = 0; i < groups.length; i++) {
    const group = groups[i]
    if (!canUseSportTupleControl(group.conditions, group.logic)) continue
    const seen = new Set<string>()
    for (const row of sportTupleRowsFromConditions(group.conditions)) {
      const key = tupleStableKey(row)
      if (seen.has(key)) return i
      seen.add(key)
    }
  }
  return null
}

export function normaliseSportTupleConditionGroup(group: RuleConditionGroup): RuleConditionGroup {
  if (!canUseSportTupleControl(group.conditions, group.logic)) return group
  return {
    ...group,
    conditions: replaceSportTupleConditions(group.conditions, sportTupleRowsFromConditions(group.conditions)),
  }
}
