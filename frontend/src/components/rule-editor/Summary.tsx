import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import type { UserTaskSchedule } from '@/api/tasks'
import type { AutomationRule, RuleSportTupleConditionValue } from '@/api/types'
import { scheduleName } from '@/lib/ruleSchedules'
import type { SupportedLanguage } from '@/i18n/languages'
import { displayTagName } from '@/lib/i18nDisplay'
import { effectiveBranches, isValidTagRecord, modifierValue } from './normalize'
import { sameId, UUID_PATTERN } from '@/lib/uuid'
import { conditionFieldLabel, currentLanguage, findFieldDef, operatorLabel, optionLabel } from './catalog'
import { sportDetailLabel, sportLabel } from '@/lib/sportTaxonomy'
import { displayNumberValue, unitLabel } from './units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import {
  formatDistanceCompact as formatUnitDistanceCompact,
  formatElevation as formatUnitElevation,
  formatPace as formatUnitPace,
  formatSpeed as formatUnitSpeed,
  formatTemperature,
  type UnitFormatOptions,
} from '@/lib/units'
import { fmtNumber } from '@/lib/format'
import { countingAreaLabels, validCountingParams } from './counting'

function fieldLabel(field: string, t: TFunction): string {
  const key = `automationRules.summary.fields.${field}`
  const label = t(key)
  return label === key ? t('automationRules.summary.unknownField') : label
}

function hasActionLabel(action: string, t: TFunction): boolean {
  const key = `automationRules.summary.actions.${action}`
  return t(key) !== key
}

function yesNo(value: unknown, t: TFunction): string {
  return value ? t('ruleEditor.choices.yes') : t('ruleEditor.choices.no')
}

function numericConditionValue(value: unknown): number | null {
  if (value === null || value === undefined || value === '') return null
  const numeric = Number(value)
  return Number.isFinite(numeric) ? numeric : null
}

function formatNumericConditionValue(field: string, value: unknown, unitOptions: UnitFormatOptions): string | null {
  const numeric = numericConditionValue(value)
  if (numeric == null) return null
  const def = findFieldDef(field)
  const unit = def?.unit
  if (def && unit === 'length_per_distance') {
    const display = Number(displayNumberValue(def, numeric, unitOptions))
    return `${fmtNumber(display, {}, unitOptions.locale)} ${unitLabel(unit, unitOptions)}`
  }
  if (field === 'moving_ratio') return `${fmtNumber(numeric, {}, unitOptions.locale)}%`
  if (unit === 'length') return formatUnitElevation(numeric, unitOptions)
  if (unit === 'distance') return formatUnitDistanceCompact(numeric, unitOptions)
  if (unit === 'speed') return formatUnitSpeed(numeric, unitOptions)
  if (unit === 'pace') return formatUnitPace(numeric * 60, unitOptions)
  if (unit === 'temperature') return formatTemperature(numeric, unitOptions)
  return null
}

type SummaryTag = {
  id: string
  name: string
  is_system?: boolean
  display_key?: string | null
  system_code?: string | null
}

function formatTagReference(value: string, tags: SummaryTag[] | undefined, tagsLoaded: boolean, t: TFunction): string {
  const trimmed = value.trim()
  if (!trimmed) return ''
  const tag = tags?.find(item => isValidTagRecord(item) && sameId(item.id, trimmed))
  if (tag) return `"${displayTagName(tag, t)}"`
  if (!tagsLoaded) return ''
  return UUID_PATTERN.test(trimmed) ? t('automationRules.summary.unknownTag') : value
}

export function formatConditionValue(
  c: { field: string; op: string; value?: unknown },
  t: TFunction,
  language: SupportedLanguage,
  unitOptions: UnitFormatOptions,
  tags?: SummaryTag[],
  tagsLoaded = tags !== undefined,
): string {
  if (c.op === 'is_null' || c.op === 'is_not_null') return ''
  if (c.field === 'sport_tuple') return formatSportTupleConditionValue(c.value, t, language)
  if (typeof c.value === 'boolean') return yesNo(c.value, t)
  if (c.value === null || c.value === undefined) return ''

  const def = findFieldDef(c.field)
  if (Array.isArray(c.value))
    return c.value
      .map(value => formatConditionValue({ ...c, value }, t, language, unitOptions, tags, tagsLoaded))
      .join(', ')
  if (def?.inputType === 'tag') {
    return formatTagReference(String(c.value), tags, tagsLoaded, t)
  }
  if (typeof c.value === 'object') {
    const details = c.value as Record<string, unknown>
    if ('segment_id' in c.value)
      return [
        details.segment_id,
        details.rank != null
          ? t('ruleEditor.rank') + ' ' + details.rank
          : t('ruleEditor.time_s') + ' ' + details.time_s,
      ].join(' · ')
    if (c.field === 'geofence' && 'check' in c.value) {
      return [details.check, details.mode, details.shape]
        .map(key => t(`ruleEditor.geofence.${key}`, { defaultValue: t('common.unknown') }))
        .concat(details.min_dwell_s ? [details.min_dwell_s + ' s'] : [])
        .join(' · ')
    }
    return t('common.unknown')
  }
  const value = c.field === 'source' ? String(c.value).toLowerCase() : String(c.value)
  const option = def?.options.find(o => o.value === value)
  if (option) return optionLabel(c.field, option, t, language)
  const v = String(c.value)
  // Sport type -> localized label
  if (c.field === 'sport_type') return sportLabel(v, null, { language })
  const formattedNumeric = formatNumericConditionValue(c.field, c.value, unitOptions)
  if (formattedNumeric) return formattedNumeric
  if (c.field.includes('elevation') || c.field.includes('ascent') || c.field.includes('descent')) {
    const n = Number(v)
    if (!isNaN(n)) return formatUnitElevation(n, unitOptions)
  }
  // Between: "min,max" → formatted
  if (c.op === 'between' && v.includes(',')) {
    const [lo, hi] = v.split(',', 2)
    const loN = Number(lo),
      hiN = Number(hi)
    if (!isNaN(loN) && !isNaN(hiN)) {
      const formattedLo = formatNumericConditionValue(c.field, loN, unitOptions)
      const formattedHi = formatNumericConditionValue(c.field, hiN, unitOptions)
      if (formattedLo && formattedHi) return `${formattedLo}–${formattedHi}`
    }
    return `${lo}–${hi}`
  }
  return v
}

function formatSportTupleConditionValue(value: unknown, t: TFunction, language: SupportedLanguage): string {
  if (!Array.isArray(value)) return ''
  return value
    .map(entry => {
      if (!entry || typeof entry !== 'object') return t('common.unknown')
      const tuple = entry as RuleSportTupleConditionValue
      const parts = [sportDetailLabel(tuple.sport_type, tuple.sub_type ?? null, language)]
      if (tuple.is_electric !== undefined)
        parts.push(`${t('automationRules.summary.modifiers.electric')}=${yesNo(tuple.is_electric, t)}`)
      if (tuple.is_indoor !== undefined)
        parts.push(`${t('automationRules.summary.modifiers.indoor')}=${yesNo(tuple.is_indoor, t)}`)
      if (tuple.is_virtual !== undefined)
        parts.push(`${t('automationRules.summary.modifiers.virtual')}=${yesNo(tuple.is_virtual, t)}`)
      if (tuple.is_commute !== undefined)
        parts.push(`${t('automationRules.summary.modifiers.commute')}=${yesNo(tuple.is_commute, t)}`)
      return parts.join(', ')
    })
    .join(` ${t('ruleEditor.logic.or')} `)
}

export function formatCountingParams(params: Record<string, unknown> | undefined, t: TFunction): string {
  if (!validCountingParams(params)) return t('automationRules.reasons.invalid_params')
  const direction = t(params.counts ? 'counting.rule.counts' : 'counting.rule.excluded')
  return [direction, countingAreaLabels(params.areas, t)].join(' · ')
}

function textEditGuard(action: string, params: Record<string, unknown>, t: TFunction): string {
  if (action === 'set_description')
    return t(params.only_if_empty === false ? 'ruleEditor.text.replace' : 'ruleEditor.text.onlyEmpty')
  return params.overwrite_manual === true ? t('ruleEditor.text.overwrite') : ''
}

export function formatActionParams(
  action: string,
  params: Record<string, unknown> | undefined,
  tags: SummaryTag[] | undefined,
  tagsLoaded: boolean,
  t: TFunction,
  language: SupportedLanguage,
  schedules?: UserTaskSchedule[],
): string {
  if (action === 'set_counting') return formatCountingParams(params, t)
  if (!params) return ''
  if (!hasActionLabel(action, t)) return ''
  if (action === 'run_task') {
    // Without the list (not loaded yet) the schedule cannot be named, and is not called unknown either.
    if (!schedules) return ''
    const schedule = schedules.find(s => sameId(s.id, String(params.schedule_id ?? '')))
    return schedule ? `"${scheduleName(schedule)}"` : t('automationRules.summary.unknownSchedule')
  }
  if ((action === 'add_tag' || action === 'remove_tag') && params.tag_id) {
    return formatTagReference(String(params.tag_id), tags, tagsLoaded, t)
  }
  if (action === 'set_field' && params.field) {
    const label = fieldLabel(String(params.field), t)
    return `${label} = ${typeof params.value === 'boolean' ? yesNo(params.value, t) : params.value}`
  }
  if (action === 'set_sport_type')
    return sportDetailLabel(
      String(params.sport_type || ''),
      params.sub_type == null ? null : String(params.sub_type),
      language,
    )
  if (action === 'webhook') {
    try {
      const url = new URL(String(params.url))
      return ['https:', 'http:'].includes(url.protocol) ? url.origin : t('common.unknown')
    } catch {
      return t('common.unknown')
    }
  }
  if (action === 'notify') return String(params.template ?? '')
  if (['set_indoor', 'set_virtual', 'set_electric', 'set_commute'].includes(action)) {
    const value = modifierValue(params, action.slice(4))
    return value === undefined ? t('common.unknown') : yesNo(value, t)
  }
  if (action === 'prepend_title' || action === 'append_title' || action === 'set_description') {
    const guard = textEditGuard(action, params, t)
    return ['"' + String(params.template ?? '') + '"', guard].filter(Boolean).join(' · ')
  }
  if (action === 'set_name') return `"${params.template || ''}"`
  if (action === 'set_visibility' || action === 'set_intensity') {
    const key = action.slice(4)
    const option = findFieldDef(key)?.options.find(o => o.value === params[key])
    return option ? optionLabel(key, option, t, language) : String(params[key] ?? '')
  }
  if (action === 'set_gear' && params.gear_id) return String(params.gear_id)
  return ''
}
export function actionLabel(action: string, t: TFunction): string {
  return hasActionLabel(action, t)
    ? t(`automationRules.summary.actions.${action}`)
    : t('automationRules.summary.unknownAction')
}

export function RuleSummary({
  rule,
  tags,
  tagsLoaded,
  schedules,
}: {
  rule: AutomationRule
  tags?: SummaryTag[]
  tagsLoaded?: boolean
  schedules?: UserTaskSchedule[]
}) {
  const { t, i18n } = useTranslation()
  const language = currentLanguage(i18n.language)
  const { options } = useUnitFormatters()
  const isTagsLoaded = tagsLoaded ?? tags !== undefined
  const branches = effectiveBranches(rule)
  if (!branches) return <p className="text-sm text-amber-700 dark:text-amber-300">{t('ruleEditor.unreadable')}</p>
  return (
    <div className="space-y-1 break-words text-sm text-neutral-600 dark:text-neutral-300">
      {branches.map((branch, index) => {
        const groups = branch.condition_groups ?? []
        const conditions = groups
          .map(group => {
            const text = (group.conditions ?? [])
              .map(c => {
                const field = findFieldDef(c.field)
                const label = field
                  ? conditionFieldLabel(field, t, language, rule.trigger_event)
                  : fieldLabel(c.field, t)
                return [
                  label,
                  operatorLabel(c.op, t, c.field),
                  formatConditionValue(c, t, language, options, tags, isTagsLoaded),
                ]
                  .filter(Boolean)
                  .join(' ')
              })
              .join(
                ' ' +
                  t(group.logic?.trim().toLowerCase() === 'or' ? 'ruleEditor.logic.or' : 'ruleEditor.logic.and') +
                  ' ',
              )
            return groups.length > 1 ? '(' + text + ')' : text
          })
          .join(' ' + t('ruleEditor.logic.and') + ' ')
        const actions = (branch.actions ?? [])
          .map(
            a =>
              actionLabel(a.action, t) +
              '(' +
              formatActionParams(a.action, a.params, tags, isTagsLoaded, t, language, schedules) +
              ')',
          )
          .join(', ')
        const prefix = t(
          branch.type === 'if'
            ? 'automationRules.summary.if'
            : branch.type === 'else'
              ? 'automationRules.summary.else'
              : 'automationRules.summary.elseIf',
        )
        return (
          <div key={index}>
            <p>
              {prefix} {conditions}
            </p>
            <p>
              {t('automationRules.summary.then')} {actions}
            </p>
          </div>
        )
      })}
    </div>
  )
}
