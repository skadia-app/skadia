import type { TFunction } from 'i18next'
import type { Tag } from '@/api/tags'
import type { AutomationRule, RuleConditionGroup, RuleCondition, RuleAction, RuleBranch } from '@/api/types'
import type { SupportedLanguage } from '@/i18n/languages'
import { canonicalUuid, sameId } from '@/lib/uuid'
import { displayTagName } from '@/lib/i18nDisplay'
import { normalizeSportTuple } from '@/lib/sportTaxonomy'
import { ruleModifierControlsForTuple } from '@/lib/ruleSportProjection'
import { RULE_ACTIONS } from '@/lib/ruleCatalog.generated'
import { editableFieldColumns, upgradeCountingAction, validCountingParams } from './counting'
import {
  modifierActionName,
  modifierActionParam,
  modifierTagSync,
  modifierTagSyncOnlySportType,
  modifierTSField,
} from '@/lib/sportModifiers'
import { RulesApplicableModifierKeys } from '@/lib/generatedRulesApplicableModifiers'
import {
  actionAllowed,
  actionLabelByValue,
  findFieldDef,
  SET_FIELD_ACTION_TO_FIELD,
  RULE_TRAIT_CONDITION_FIELD_KEYS,
} from './catalog'
import {
  RULE_TUPLE_MODIFIER_KEYS,
  modifierKeyForAction,
  normaliseSportTupleConditionGroup,
  findDuplicateSportTupleGroup,
  ACTION_MODIFIER_PARAM_BY_KEY,
  tupleDefaultModifier,
  type RuleTupleModifierKey,
} from './sport'
type Trigger = AutomationRule['trigger_event']

export function defaultCondition(trigger: Trigger): RuleCondition {
  return trigger === 'on_gear_usage_update'
    ? { field: 'gear_id', op: 'eq', value: '' }
    : { field: 'title', op: 'eq', value: '' }
}
export function defaultGroup(trigger: Trigger): RuleConditionGroup {
  return { logic: 'and', conditions: [defaultCondition(trigger)] }
}
// Saved JSON predates the typed editor. Never filter malformed rows or replace
// a corrupt higher-priority list with its potentially stale flat mirror.
function validList<T>(list: T[] | null | undefined, check: (item: T) => boolean): boolean {
  return list == null || (Array.isArray(list) && list.every(item => item != null && check(item)))
}

function readableCondition(c: RuleCondition): boolean {
  if (typeof c.field !== 'string' || typeof c.op !== 'string') return false
  if (c.field !== 'sport_tuple' || c.value == null) return true
  return (
    Array.isArray(c.value) &&
    c.value.every(
      (row: Record<string, unknown> | null) =>
        typeof row?.sport_type === 'string' && (row.sub_type == null || typeof row.sub_type === 'string'),
    )
  )
}

function readableGroup(group: RuleConditionGroup): boolean {
  return (
    typeof group === 'object' &&
    !Array.isArray(group) &&
    (group.logic == null || typeof group.logic === 'string') &&
    validList(group.conditions, readableCondition)
  )
}

function readableAction(action: RuleAction): boolean {
  return (
    typeof action.action === 'string' &&
    (action.params == null || (typeof action.params === 'object' && !Array.isArray(action.params)))
  )
}

export function effectiveBranches(seed?: Partial<AutomationRule> | null): RuleBranch[] | null {
  const branches = readBranches(seed)
  if (!branches) return null
  return branches.map(branch => ({ ...branch, actions: (branch.actions ?? []).map(upgradeCountingAction) }))
}

function readBranches(seed?: Partial<AutomationRule> | null): RuleBranch[] | null {
  if (
    !validList(
      seed?.branches,
      branch =>
        ['if', 'else_if', 'else'].includes(branch.type) &&
        validList(branch.condition_groups, readableGroup) &&
        validList(branch.actions, readableAction),
    )
  )
    return null
  if (seed?.branches?.length) return seed.branches
  if (!validList(seed?.actions, readableAction) || !validList(seed?.condition_groups, readableGroup)) return null
  if (seed?.condition_groups?.length)
    return [{ type: 'if', condition_groups: seed.condition_groups, actions: seed.actions ?? [] }]
  if (
    !validList(seed?.conditions, readableCondition) ||
    (seed?.conditions_logic != null && typeof seed.conditions_logic !== 'string')
  )
    return null
  const groups = seed?.conditions?.length
    ? [{ logic: seed.conditions_logic ?? 'and', conditions: seed.conditions }]
    : [defaultGroup(seed?.trigger_event ?? 'on_import')]
  return [{ type: 'if', condition_groups: groups, actions: seed?.actions ?? [] }]
}
export function parseBranches(seed?: Partial<AutomationRule> | null) {
  const branches = effectiveBranches(seed)
  if (!branches) return null
  return branches.map(branch => ({
    ...branch,
    condition_groups: (branch.condition_groups ?? []).map(group => ({
      ...group,
      logic: (group.logic?.trim().toLowerCase() || 'and') as RuleConditionGroup['logic'],
      conditions: (group.conditions ?? []).map(normalizeCondition),
    })),
    actions: denormaliseActions(branch.actions ?? []),
  }))
}

export type RuleTag = Pick<Tag, 'id' | 'name' | 'color' | 'category' | 'is_system' | 'system_code' | 'display_key'>
export function unavailableTag(tag: RuleTag, trigger: Trigger) {
  return trigger === 'on_import' && tag.is_system && tag.category === 'weather'
}

export function isValidTagRecord(tag: Pick<RuleTag, 'id'>): boolean {
  return typeof tag.id === 'string' && tag.id.trim() !== ''
}

export function resolveTagSelection(tags: RuleTag[], value: unknown, tagsLoaded?: boolean) {
  const validTags = tags.filter(isValidTagRecord)
  const rawValue = typeof value === 'string' ? value.trim() : ''
  const matchedTag = rawValue ? validTags.find(tag => sameId(tag.id, rawValue)) : undefined
  const values = Array.isArray(value) ? value.map(String) : rawValue ? [rawValue] : []
  const missing = Boolean(tagsLoaded && values.some(id => !validTags.some(tag => sameId(tag.id, id))))
  const selectValue = canonicalUuid(matchedTag?.id ?? rawValue)
  return { validTags, rawValue, matchedTag, missing, selectValue, values }
}

function normalizeReferenceString(value: string, field: string, reference: string): string {
  if (field === 'source') return value.toLowerCase()
  if (reference) return canonicalUuid(value)
  return value
}

export function changeOperator(condition: RuleCondition, op: string): RuleCondition {
  const { field, value } = condition
  const types = findFieldDef(field)?.valueTypes
  const from = types?.[condition.op],
    to = types?.[op]
  if (to === 'none') return { field, op }
  if (from === to && from) return { field, op, value }
  if (to === 'list' && from === 'string' && value) return { field, op, value: [value] }
  if (
    from === 'list' &&
    to === 'string' &&
    Array.isArray(value) &&
    (value.length === 1 || (findFieldDef(field)?.inputType === 'tag' && value.length > 0))
  )
    return { field, op, value: value[0] }
  return { field, op, value: to === 'list' ? [] : '' }
}
function normalizeCondition(c: RuleCondition): RuleCondition {
  const def = findFieldDef(c.field)
  const kind = def?.valueTypes[c.op]
  const reference = def?.reference ?? ''
  if (kind === 'none') return { field: c.field, op: c.op }
  if (kind === 'list') {
    const list = Array.isArray(c.value) ? c.value : typeof c.value === 'string' && c.value.length ? [c.value] : []
    return {
      ...c,
      value: [...new Set(list.map(v => (typeof v === 'string' ? normalizeReferenceString(v, c.field, reference) : v)))],
    }
  }
  if (typeof c.value === 'string') {
    const normalized = normalizeReferenceString(c.value, c.field, reference)
    return normalized === c.value ? c : { ...c, value: normalized }
  }
  if (
    reference &&
    typeof c.value === 'object' &&
    c.value !== null &&
    !Array.isArray(c.value) &&
    typeof (c.value as Record<string, unknown>).segment_id === 'string'
  ) {
    const segId = (c.value as Record<string, string>).segment_id
    const normalized = normalizeReferenceString(segId, c.field, reference)
    return normalized === segId ? c : { ...c, value: { ...c.value, segment_id: normalized } }
  }
  return c
}

export function validGeofence(value: RuleCondition['value']) {
  if (
    !value ||
    !['start', 'end', 'track', 'dwell'].includes(value.check) ||
    !['inside', 'outside'].includes(value.mode)
  )
    return false
  if (
    value.check === 'dwell' &&
    (!Number.isSafeInteger(value.min_dwell_s) || value.min_dwell_s < 0 || value.min_dwell_s > 2147483647)
  )
    return false
  if (value.shape === 'polygon') {
    if (typeof value.polygon !== 'string') return false
    try {
      const polygon = JSON.parse(value.polygon)
      const rings = polygon?.coordinates
      if (polygon?.type !== 'Polygon' || !Array.isArray(rings) || !rings.length || rings.length > 32) return false
      let remaining = 4096
      for (const ring of rings) {
        if (!Array.isArray(ring) || ring.length < 4 || ring.length > remaining) return false
        remaining -= ring.length
        for (const point of ring) {
          if (
            !Array.isArray(point) ||
            point.length !== 2 ||
            !point.every(Number.isFinite) ||
            Math.abs(point[0]) > 180 ||
            Math.abs(point[1]) > 90
          )
            return false
        }
        if (ring[0][0] !== ring.at(-1)[0] || ring[0][1] !== ring.at(-1)[1]) return false
      }
      return true
    } catch {
      return false
    }
  }
  return (
    value.shape === 'circle' &&
    Number.isFinite(value.lat) &&
    Number.isFinite(value.lon) &&
    Math.abs(value.lat) <= 90 &&
    Math.abs(value.lon) <= 180 &&
    Number.isFinite(value.radius_m) &&
    value.radius_m > 0
  )
}
function isFiniteRuleNumber(v: unknown): boolean {
  if (typeof v === 'number') return Number.isFinite(v)
  if (typeof v === 'string') return v.trim() !== '' && Number.isFinite(Number(v))
  return false
}

function hasValidNumericConditionValue(condition: RuleCondition): boolean {
  function valid(value: unknown) {
    if (!isFiniteRuleNumber(value)) return false
    const n = Number(value)
    if (condition.field === 'local_start_hour') return Number.isInteger(n) && n >= 0 && n <= 23
    if (condition.field === 'moving_ratio') return n >= 0 && n <= 100
    return true
  }
  if (condition.op === 'between') {
    if (typeof condition.value !== 'string') return false
    const parts = condition.value.split(',')
    return parts.length === 2 && parts.every(valid) && Number(parts[0]) <= Number(parts[1])
  }
  return valid(condition.value)
}

function validateConditionGroupsForSubmit(
  groups: RuleConditionGroup[],
  trigger: Trigger,
  tags: RuleTag[],
  t: TFunction,
  branchNumber?: number,
) {
  if (!groups.length) throw new Error(t('ruleEditor.minConditionRequired'))
  for (const [groupIndex, group] of groups.entries()) {
    if (!['and', 'or'].includes(group.logic) || !group.conditions.length)
      throw new Error(t('ruleEditor.minConditionRequired'))
    for (const condition of group.conditions) {
      const { field, op, value } = condition
      const def = findFieldDef(field)
      const type = def?.valueTypes[op]
      if (!def?.triggers.includes(trigger) || !type) throw new Error(t('ruleEditor.incompatible'))
      if (type === 'none') continue
      if (
        def.inputType === 'tag' &&
        (Array.isArray(value) ? value : [value]).some(
          id =>
            typeof id === 'string' &&
            tags.some(tag => isValidTagRecord(tag) && sameId(tag.id, id.trim()) && unavailableTag(tag, trigger)),
        )
      )
        throw new Error(t('ruleEditor.weatherTagUnavailable'))
      if ((type === 'number' || type === 'range') && !hasValidNumericConditionValue(condition)) {
        throw new Error(
          branchNumber === undefined
            ? t('ruleEditor.validation.numericConditionValueRequired', { index: groupIndex + 1 })
            : t('ruleEditor.validation.numericConditionValueRequiredInBranch', {
                branch: branchNumber,
                index: groupIndex + 1,
              }),
        )
      }

      if (RULE_TRAIT_CONDITION_FIELD_KEYS.has(field) && (!Array.isArray(value) || !value.length))
        throw new Error(t('ruleEditor.validation.taxonomyConditionValueRequired', { index: groupIndex + 1 }))
      const values = Array.isArray(value) ? value : [value]
      const threshold = type === 'rank' ? 'rank' : 'time_s'
      if (
        (type === 'list' &&
          (!Array.isArray(value) || !value.length || value.some(v => typeof v !== 'string' || !v.trim()))) ||
        (type === 'tupleList' && (!Array.isArray(value) || !value.length || value.some(v => !v?.sport_type))) ||
        (type === 'string' && !String(value ?? '').trim()) ||
        (type === 'bool' && typeof value !== 'boolean') ||
        (type === 'geofence' && !validGeofence(value)) ||
        (['rank', 'time'].includes(type) &&
          (!value?.segment_id || !Number.isSafeInteger(value[threshold]) || value[threshold] <= 0)) ||
        (field === 'time_of_day' && values.some(v => !def.options.some(o => o.value === v)))
      )
        throw new Error(t('ruleEditor.invalidCondition', { index: groupIndex + 1 }))
    }
  }
}

export function modifierValue(params: RuleAction['params'], key: string): boolean | undefined {
  const value = Object.hasOwn(params, key) ? params[key] : params.value
  if (typeof value !== 'boolean' || (Object.hasOwn(params, 'value') && params.value !== value)) return undefined
  return value
}
const SET_FIELD_FIELD_TO_ACTION: Record<string, string> = {
  hide_map: 'set_hide_map',
}

const MODIFIER_ACTION_SPECS = RulesApplicableModifierKeys.map(key => ({
  action: modifierActionName(key),
  field: key,
  param: modifierActionParam(key),
  tag: modifierTagSync(key)?.systemTag,
  onlySportType: modifierTagSyncOnlySportType(key),
}))

const REFERENCE_ACTION_PARAMS = new Map(
  RULE_ACTIONS.filter(def => def.reference && !def.external).map(def => [def.action, def.params]),
)

function normalizeActionReferenceParams(action: RuleAction): RuleAction {
  const paramKeys = REFERENCE_ACTION_PARAMS.get(action.action)
  if (!paramKeys?.length || !action.params) return action
  let nextParams: Record<string, any> | null = null
  for (const key of paramKeys) {
    const val = action.params[key]
    if (typeof val === 'string') {
      const normalized = canonicalUuid(val)
      if (normalized !== val) {
        nextParams ??= { ...action.params }
        nextParams[key] = normalized
      }
    }
  }
  return nextParams ? { ...action, params: nextParams } : action
}

/** When loading saved rules, translate set_field actions back to frontend action types. */
function denormaliseActions(raw: RuleAction[]): RuleAction[] {
  const out: RuleAction[] = []
  for (let i = 0; i < raw.length; i++) {
    const a = normalizeActionReferenceParams({ ...raw[i], params: raw[i].params ?? {} })
    if (a.action === 'set_field' && a.params?.field && SET_FIELD_FIELD_TO_ACTION[a.params.field]) {
      out.push({ action: SET_FIELD_FIELD_TO_ACTION[a.params.field], params: { value: a.params.value } })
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

function dedupeSystemTagActions(
  actions: RuleAction[],
  tagForAction: (action: RuleAction) => RuleTag | undefined,
  t: TFunction,
): RuleAction[] {
  const out: RuleAction[] = []
  const modifierState = new Map<string, boolean>()
  const specs = MODIFIER_ACTION_SPECS
  const cyclingActionContext = actions.some(
    action => action.action === 'set_sport_type' && action.params?.sport_type === 'cycling',
  )

  function tagAppliesToModifier(spec: (typeof MODIFIER_ACTION_SPECS)[number], tag: RuleTag): boolean {
    if (!spec.tag) return false
    if (!tag.is_system || tag.system_code !== spec.field) return false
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
      const value = action.params?.[spec.param] ?? action.params?.value
      for (let i = out.length - 1; i >= 0; i--) {
        const existing = out[i]
        const tag = tagForAction(existing)
        if (!tag || !tagAppliesToModifier(spec, tag)) continue
        if (existing.action === 'add_tag' && value === true) {
          out.splice(i, 1)
        } else if (existing.action === 'add_tag' && value === false) {
          throw new Error(
            t('ruleEditor.errors.actionConflictsTag', { action: `${spec.action}(false)`, tag: displayTagName(tag, t) }),
          )
        } else if (existing.action === 'remove_tag' && value === true) {
          throw new Error(
            t('ruleEditor.errors.actionConflictsTagRemoval', {
              action: `${spec.action}(true)`,
              tag: displayTagName(tag, t),
            }),
          )
        }
      }
      modifierState.set(spec.action, value === true)
      out.push(action)
      continue
    }

    const tag = tagForAction(action)
    if ((action.action === 'add_tag' || action.action === 'remove_tag') && tag) {
      const matchingSpec = specs.find(s => tagAppliesToModifier(s, tag))
      if (matchingSpec) {
        const state = modifierState.get(matchingSpec.action)
        if (action.action === 'add_tag' && state === true) {
          continue
        }
        if (action.action === 'add_tag' && state === false) {
          throw new Error(
            t('ruleEditor.errors.actionConflictsTag', {
              action: `${matchingSpec.action}(false)`,
              tag: displayTagName(tag, t),
            }),
          )
        }
        if (action.action === 'remove_tag' && state === true) {
          throw new Error(
            t('ruleEditor.errors.actionConflictsTagRemoval', {
              action: `${matchingSpec.action}(true)`,
              tag: displayTagName(tag, t),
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
  const modifier = modifierKeyForAction(action.action)
  if (modifier && modifierValue(action.params, modifierActionParam(modifier)) === undefined)
    return t('ruleEditor.validation.chooseYesNo')
  switch (action.action) {
    case 'webhook':
      return nonEmptyParam(action.params, 'url') ? null : t('ruleEditor.webhookUrl')
    case 'notify':
      return nonEmptyParam(action.params, 'template') ? null : t('ruleEditor.notification')
    case 'set_counting':
      return validCountingParams(action.params) ? null : t('counting.rule.required')
    case 'set_field':
      return editableFieldColumns.includes(action.params.field) && typeof action.params.value === 'boolean'
        ? null
        : t('ruleEditor.validation.chooseYesNo')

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
    case 'prepend_title':
    case 'append_title':
    case 'set_description': {
      const description = action.action === 'set_description'
      const key = description ? 'only_if_empty' : 'overwrite_manual'
      const limit = description ? 2000 : 200
      const template = action.params.template
      if (typeof template !== 'string' || !template.trim()) return t('ruleEditor.text.required')
      if (Array.from(template).length > limit) return t('ruleEditor.text.limit', { limit })
      if (!description && /\{\s*title\s*(?:\|[^}]*)?\}/.test(template)) return t('ruleEditor.text.recursive')
      if (key in action.params && typeof action.params[key] !== 'boolean') return t('ruleEditor.validation.chooseYesNo')
      return null
    }
    case 'set_name':
      return nonEmptyParam(action.params, 'template') ? null : t('ruleEditor.validation.enterTitleTemplate')
    case 'set_intensity':
      return nonEmptyParam(action.params, 'intensity') ? null : t('ruleEditor.validation.chooseIntensity')
    case 'set_hide_map':
      return action.params?.value === true || action.params?.value === false
        ? null
        : t('ruleEditor.validation.chooseYesNo')
    default:
      return null
  }
}

function validateRuleActionsForSubmit(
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

function normaliseActions(raw: RuleAction[], tags: RuleTag[], t: TFunction): RuleAction[] {
  const validTags = tags.filter(isValidTagRecord)
  const tagForAction = (action: RuleAction) => {
    const rawId = typeof action.params?.tag_id === 'string' ? action.params.tag_id.trim() : ''
    return rawId ? validTags.find(tag => sameId(tag.id, rawId)) : undefined
  }
  const normalized: RuleAction[] = []
  for (const a of raw) {
    const mod = modifierKeyForAction(a.action)
    if (mod) {
      const key = modifierActionParam(mod)
      normalized.push({ action: a.action, params: { [key]: modifierValue(a.params, key) } })
      continue
    }
    const fieldName = SET_FIELD_ACTION_TO_FIELD[a.action]
    if (fieldName) {
      normalized.push({ action: 'set_field', params: { field: fieldName, value: a.params.value } })
      continue
    }
    if (a.action === 'set_sport_type') {
      const tuple = normalizeSportTuple(
        String(a.params?.sport_type ?? ''),
        a.params?.sub_type == null ? null : String(a.params.sub_type),
      )
      const subType = tuple.subType && tuple.subType !== 'generic' ? tuple.subType : ''
      normalized.push({
        action: 'set_sport_type',
        params: {
          sport_type: tuple.sportType,
          sub_type: subType,
        },
      })
      const controls = ruleModifierControlsForTuple(tuple.sportType, subType)
      for (const control of controls) {
        if (!control.actionApplicable) continue
        const key = control.key as RuleTupleModifierKey
        const paramKey = ACTION_MODIFIER_PARAM_BY_KEY[key]
        const value = a.params?.[paramKey] ?? tupleDefaultModifier(tuple.sportType, subType, key)
        if (value === undefined) continue
        normalized.push({
          action: MODIFIER_ACTION_SPECS.find(spec => spec.param === paramKey)!.action,
          params: { [paramKey]: value === true },
        })
      }
      continue
    }
    if (a.action === 'webhook' && a.params && 'allowlist' in a.params) {
      const { allowlist: _legacyAllowlist, ...params } = a.params
      normalized.push({ ...a, params })
      continue
    }
    normalized.push(normalizeActionReferenceParams(a))
  }
  return dedupeSystemTagActions(normalized, tagForAction, t)
}

export function serializeBranches(
  branches: RuleBranch[],
  trigger: Trigger,
  tags: RuleTag[],
  t: TFunction,
  language: SupportedLanguage,
) {
  const result = branches.map((branch, index) => {
    const { type, actions } = branch
    if (
      (index === 0 && type !== 'if') ||
      (index > 0 && type !== 'else_if' && !(type === 'else' && index === branches.length - 1)) ||
      (type === 'else' && branch.condition_groups.length)
    )
      throw new Error(t('ruleEditor.incompatible'))
    if (!actions.length) throw new Error(t('ruleEditor.minActionRequired'))
    if (actions.some(a => !actionAllowed(a.action, trigger))) throw new Error(t('ruleEditor.incompatible'))
    if (actions.filter(a => a.action === 'set_sport_type').length > 1)
      throw new Error(t('ruleEditor.validation.duplicateSportAction', { index: index + 1 }))
    if (
      trigger === 'on_gear_usage_update' &&
      actions.some(a => a.action === 'notify' && /\{[^}]+\}/.test(a.params.template))
    )
      throw new Error(t('ruleEditor.validation.gearNotificationText', { index: index + 1 }))
    validateRuleActionsForSubmit(
      actions,
      t,
      language,
      index ? t('ruleEditor.validation.branchActionSurface') : undefined,
    )
    const groups = branch.condition_groups
      .map(normaliseSportTupleConditionGroup)
      .map(group => ({ ...group, conditions: group.conditions.map(normalizeCondition) }))
    if (type !== 'else') validateConditionGroupsForSubmit(groups, trigger, tags, t, index || undefined)
    const duplicate = findDuplicateSportTupleGroup(groups)
    if (duplicate !== null)
      throw new Error(t('ruleEditor.validation.duplicateSportSelection', { index: duplicate + 1 }))
    return { type, condition_groups: groups, actions: normaliseActions(actions, tags, t) }
  })
  const { condition_groups, actions } = result[0]
  // A mixed group expression has no equivalent flat representation.
  const flat = condition_groups.length === 1 ? condition_groups[0] : undefined
  return {
    branches: result.length > 1 ? result : null,
    condition_groups,
    actions,
    conditions: flat?.conditions ?? [],
    conditions_logic: flat?.logic ?? 'and',
  }
}
