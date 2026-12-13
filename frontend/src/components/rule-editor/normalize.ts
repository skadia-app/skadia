import type { RuleCondition, RuleConditionGroup, AutomationRule, RuleAction } from '@/api/types'
import type { TFunction } from 'i18next'
import { RULE_TRAIT_CONDITION_FIELD_KEYS, findFieldDef, actionLabelByValue } from './catalog'
import { RulesApplicableModifierKeys } from '@/lib/generatedRulesApplicableModifiers'
import {
  modifierActionName,
  modifierActionParam,
  modifierTagSync,
  modifierTagSyncOnlySportType,
  modifierTSField,
} from '@/lib/sportModifiers'
import { normalizeSportTuple } from '@/lib/sportTaxonomy'
import { RULE_TUPLE_MODIFIER_KEYS } from './sport'
import type { SupportedLanguage } from '@/i18n/languages'

// ---------------------------------------------------------------------------
// Helper
// ---------------------------------------------------------------------------

export function defaultCondition(): RuleCondition {
  return { field: 'title', op: 'eq', value: '' }
}

export function defaultGroup(): RuleConditionGroup {
  return { logic: 'and', conditions: [defaultCondition()] }
}

/** Normalise a rule to always have condition_groups (migrate flat conditions if needed) */
export function normaliseGroups(rule?: AutomationRule | null): RuleConditionGroup[] {
  if (rule?.condition_groups && rule.condition_groups.length > 0) {
    return rule.condition_groups
  }
  if (rule?.conditions && rule.conditions.length > 0) {
    return [{ logic: rule.conditions_logic ?? ('and' as 'and' | 'or'), conditions: rule.conditions }]
  }
  return [defaultGroup()]
}

/** Flatten groups to a single condition list + logic for legacy API compat */
export function flattenGroups(groups: RuleConditionGroup[]): {
  conditions: RuleCondition[]
  conditions_logic: 'and' | 'or'
} {
  const all: RuleCondition[] = groups.flatMap(g => g.conditions)
  return { conditions: all, conditions_logic: groups[0]?.logic ?? 'and' }
}

function isFiniteRuleNumber(v: unknown): boolean {
  if (typeof v === 'number') return Number.isFinite(v)
  if (typeof v === 'string') return v.trim() !== '' && Number.isFinite(Number(v))
  return false
}

const NUMERIC_CONDITION_OPS = ['gt', 'lt', 'gte', 'lte', 'between']

function hasValidNumericConditionValue(condition: RuleCondition): boolean {
  if (condition.op === 'between') {
    if (typeof condition.value !== 'string') return false
    const parts = condition.value.split(',')
    return parts.length === 2 && parts.every(isFiniteRuleNumber)
  }
  return isFiniteRuleNumber(condition.value)
}

export function validateConditionGroupsForSubmit(groups: RuleConditionGroup[], t: TFunction, branchNumber?: number) {
  for (let groupIndex = 0; groupIndex < groups.length; groupIndex++) {
    for (const condition of groups[groupIndex].conditions) {
      if (condition.op !== 'is_null' && condition.op !== 'is_not_null') {
        const isNumeric =
          findFieldDef(condition.field)?.inputType === 'number' || NUMERIC_CONDITION_OPS.includes(condition.op)
        if (isNumeric && !hasValidNumericConditionValue(condition)) {
          throw new Error(
            branchNumber === undefined
              ? t('ruleEditor.validation.numericConditionValueRequired', { index: groupIndex + 1 })
              : t('ruleEditor.validation.numericConditionValueRequiredInBranch', {
                  branch: branchNumber,
                  index: groupIndex + 1,
                }),
          )
        }
      }
      if (!RULE_TRAIT_CONDITION_FIELD_KEYS.has(condition.field)) continue
      if (!Array.isArray(condition.value) || condition.value.length === 0) {
        throw new Error(t('ruleEditor.validation.taxonomyConditionValueRequired', { index: groupIndex + 1 }))
      }
    }
  }
}

// ---------------------------------------------------------------------------
// set_field action normalisation helpers
// ---------------------------------------------------------------------------

// Frontend-only action types that map to the generic set_field backend action.
// This lets us show dedicated dropdowns in the UI while storing canonical JSON.
export const SET_FIELD_ACTION_TO_FIELD: Record<string, string> = {
  set_exclude_from_stats: 'exclude_from_stats',
  set_exclude_from_heatmap: 'exclude_from_heatmap',
  set_hide_map: 'hide_map',
}

const SET_FIELD_FIELD_TO_ACTION: Record<string, string> = {
  exclude_from_stats: 'set_exclude_from_stats',
  exclude_from_heatmap: 'set_exclude_from_heatmap',
  hide_map: 'set_hide_map',
}

export const MODIFIER_ACTION_SPECS = RulesApplicableModifierKeys.map(key => ({
  action: modifierActionName(key),
  field: key,
  param: modifierActionParam(key),
  tag: modifierTagSync(key)?.systemTag,
  onlySportType: modifierTagSyncOnlySportType(key),
}))

/** When loading saved rules, translate set_field actions back to frontend action types. */
export function denormaliseActions(raw: RuleAction[]): RuleAction[] {
  const out: RuleAction[] = []
  for (let i = 0; i < raw.length; i++) {
    const a = raw[i]
    if (a.action === 'set_field' && a.params?.field && SET_FIELD_FIELD_TO_ACTION[a.params.field]) {
      out.push({ action: SET_FIELD_FIELD_TO_ACTION[a.params.field], params: { value: a.params.value ?? false } })
      continue
    }
    if (a.action === 'set_sport_type') {
      const tuple = normalizeSportTuple(
        String(a.params?.sport_type ?? ''),
        a.params?.sub_type == null ? null : String(a.params.sub_type),
      )
      const params: Record<string, any> = {
        ...a.params,
        sport_type: tuple.sportType,
        sub_type: tuple.subType && tuple.subType !== 'generic' ? tuple.subType : '',
      }
      for (const key of RULE_TUPLE_MODIFIER_KEYS) {
        const value = tuple.modifiers[modifierTSField(key) as keyof typeof tuple.modifiers]
        if (value !== undefined) params[modifierActionParam(key)] = value
      }
      out.push({ action: 'set_sport_type', params })
      continue
    }
    out.push(a)
  }
  return out
}

export function dedupeSystemTagActions(
  actions: RuleAction[],
  tagNameForAction: (action: RuleAction) => string | undefined,
  t: TFunction,
): RuleAction[] {
  const out: RuleAction[] = []
  const modifierState = new Map<string, boolean>()
  const specs = MODIFIER_ACTION_SPECS
  const cyclingActionContext = actions.some(
    action => action.action === 'set_sport_type' && action.params?.sport_type === 'cycling',
  )

  function tagAppliesToModifier(spec: (typeof MODIFIER_ACTION_SPECS)[number], tagName: string): boolean {
    if (!spec.tag) return false
    if (spec.tag !== tagName) return false
    if (spec.onlySportType === 'cycling') return cyclingActionContext
    if (spec.onlySportType)
      return actions.some(
        action => action.action === 'set_sport_type' && action.params?.sport_type === spec.onlySportType,
      )
    return true
  }

  for (const action of actions) {
    const spec = specs.find(s => s.action === action.action)
    if (spec) {
      const value = action.params?.[spec.param] ?? action.params?.value ?? true
      for (let i = out.length - 1; i >= 0; i--) {
        const existing = out[i]
        const tagName = tagNameForAction(existing)
        if (!tagName || !tagAppliesToModifier(spec, tagName)) continue
        if (existing.action === 'add_tag' && value === true) {
          out.splice(i, 1)
        } else if (existing.action === 'add_tag' && value === false) {
          throw new Error(t('ruleEditor.errors.actionConflictsTag', { action: `${spec.action}(false)`, tag: spec.tag }))
        } else if (existing.action === 'remove_tag' && value === true) {
          throw new Error(
            t('ruleEditor.errors.actionConflictsTagRemoval', { action: `${spec.action}(true)`, tag: spec.tag }),
          )
        }
      }
      modifierState.set(spec.action, value === true)
      out.push(action)
      continue
    }

    const tagName = tagNameForAction(action)
    if ((action.action === 'add_tag' || action.action === 'remove_tag') && tagName) {
      const matchingSpec = specs.find(s => tagAppliesToModifier(s, tagName))
      if (matchingSpec) {
        const state = modifierState.get(matchingSpec.action)
        if (action.action === 'add_tag' && state === true) {
          continue
        }
        if (action.action === 'add_tag' && state === false) {
          throw new Error(
            t('ruleEditor.errors.actionConflictsTag', {
              action: `${matchingSpec.action}(false)`,
              tag: matchingSpec.tag,
            }),
          )
        }
        if (action.action === 'remove_tag' && state === true) {
          throw new Error(
            t('ruleEditor.errors.actionConflictsTagRemoval', {
              action: `${matchingSpec.action}(true)`,
              tag: matchingSpec.tag,
            }),
          )
        }
      }
    }

    out.push(action)
  }
  return out
}

function nonEmptyParam(params: Record<string, any> | undefined, key: string): boolean {
  const value = params?.[key]
  return typeof value === 'string' ? value.trim() !== '' : value !== undefined && value !== null
}

function validateRuleActionForSubmit(action: RuleAction, t: TFunction): string | null {
  switch (action.action) {
    case 'set_gear':
      return nonEmptyParam(action.params, 'gear_id') ? null : t('ruleEditor.validation.chooseGear')
    case 'run_task':
      return nonEmptyParam(action.params, 'schedule_id') ? null : t('ruleEditor.validation.chooseSchedule')
    case 'add_tag':
    case 'remove_tag':
      return nonEmptyParam(action.params, 'tag_id') ? null : t('ruleEditor.validation.chooseTag')
    case 'set_visibility':
      return nonEmptyParam(action.params, 'visibility') ? null : t('ruleEditor.validation.chooseVisibility')
    case 'set_sport_type':
      return nonEmptyParam(action.params, 'sport_type') ? null : t('ruleEditor.validation.chooseSport')
    case 'set_name':
      return nonEmptyParam(action.params, 'template') ? null : t('ruleEditor.validation.enterTitleTemplate')
    case 'set_intensity':
      return nonEmptyParam(action.params, 'intensity') ? null : t('ruleEditor.validation.chooseIntensity')
    case 'set_exclude_from_stats':
    case 'set_exclude_from_heatmap':
    case 'set_hide_map':
      return action.params?.value === true || action.params?.value === false
        ? null
        : t('ruleEditor.validation.chooseYesNo')
    default:
      return null
  }
}

export function validateRuleActionsForSubmit(
  actions: RuleAction[],
  t: TFunction,
  language: SupportedLanguage,
  surface = t('ruleEditor.validation.actionSurface'),
) {
  for (let i = 0; i < actions.length; i++) {
    const action = actions[i]
    const missing = validateRuleActionForSubmit(action, t)
    if (!missing) continue
    const label = actionLabelByValue(action.action, t, language)
    throw new Error(t('ruleEditor.validation.incompleteAction', { surface, label, missing }))
  }
}
