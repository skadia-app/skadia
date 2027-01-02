import { Fragment } from 'react'
import { useTranslation } from 'react-i18next'
import { TriangleAlert } from 'lucide-react'
import type { AutomationRule, RuleAction, RuleBranch, RuleCondition, RuleConditionGroup } from '@/api/types'
import { sportLabel } from '@/lib/sportTaxonomy'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { actionLabel, formatActionParams, formatConditionValue } from '../rule-editor/Summary'
import {
  conditionFieldLabel,
  currentLanguage,
  findFieldDef,
  operatorLabel,
  TRIGGER_LABEL_KEYS,
} from '../rule-editor/catalog'
import { countingAreaLabels, legacyCountingAreas } from '../rule-editor/counting'
import { effectiveBranches, validGeofence } from '../rule-editor/normalize'
import { isRecord } from '@/lib/isRecord'
import { textValue } from '@/lib/textValue'
import { fmtNumber } from '@/lib/format'

const labels: Record<string, string> = {
  name: 'chatPage.confirm.preview.name',
  trigger_event: 'ruleEditor.trigger',
  is_active: 'chatPage.confirm.preview.rule.status',
  priority: 'ruleEditor.priority',
  stop_on_match: 'ruleEditor.stopFurtherRules',
  apply_retroactively: 'chatPage.confirm.preview.rule.retroactive',
  conditions: 'ruleEditor.conditions',
  conditions_logic: 'chatPage.confirm.preview.rule.logic',
  condition_groups: 'chatPage.confirm.preview.rule.groups',
  actions: 'chatPage.confirm.preview.rule.actions',
  branches: 'chatPage.confirm.preview.rule.branches',
}

// Keep history and diffs safe even when the preview predates URL masking.
function destination(raw: unknown) {
  try {
    const url = new URL(textValue(raw))
    if (url.protocol === 'https:' || url.protocol === 'http:') return url.origin + url.pathname
  } catch {
    /* Invalid legacy destination. */
  }
  return ''
}

export default function RuleConfirmationPreview({ preview }: { preview: Record<string, unknown> }) {
  const { t, i18n } = useTranslation()
  const { options } = useUnitFormatters()
  const language = currentLanguage(i18n.language)
  const names = isRecord(preview.target_names) ? preview.target_names : {}
  const changes = Array.isArray(preview.changes) ? preview.changes.filter(isRecord) : []
  const warnings = Array.isArray(preview.sensitive_actions) ? preview.sensitive_actions.filter(isRecord) : []
  const filter = isRecord(preview.filter) ? preview.filter : {}
  const unknown = t('common.unknown')
  const rule = preview.rule
  if (!isRecord(rule)) return <p>{t('ruleEditor.unreadable')}</p>
  const branches = effectiveBranches(rule)
  // Included rules always do, whatever their setting says.
  const reachesOlder = preview.reaches_older_activities === true
  const trigger = textValue(rule.trigger_event)
  const conditionLogic = rule.conditions_logic
  const logicChange = changes.find(change => change.field === 'conditions_logic')
  const target = (id: unknown) =>
    textValue(names[textValue(id).toLowerCase()]) || t('chatPage.confirm.preview.rule.unknownTarget')
  const logic = (value: unknown) => t(value === 'or' ? 'ruleEditor.logic.or' : 'ruleEditor.logic.and')

  function geofence(raw: unknown) {
    if (!isRecord(raw)) return t('ruleEditor.unreadable')
    // Match the engine's legacy defaults and numeric string support.
    const numeric = (v: unknown) => (typeof v === 'number' || textValue(v) ? Number(v) : Number.NaN)
    const value = {
      check: textValue(raw.check) || 'start',
      mode: textValue(raw.mode) || 'inside',
      shape: textValue(raw.shape) || 'circle',
      lat: numeric(raw.lat),
      lon: numeric(raw.lon),
      radius_m: numeric(raw.radius_m),
      min_dwell_s: numeric(raw.min_dwell_s),
      polygon: textValue(raw.polygon),
    }
    if (!validGeofence(value)) return t('ruleEditor.unreadable')
    const fmt = (value: number) => fmtNumber(value, { maximumSignificantDigits: 17, useGrouping: false }, language)
    const parts = [value.check, value.mode, value.shape].map(key => t(`ruleEditor.geofence.${key}`))
    if (value.check === 'dwell') parts.push(t('ruleEditor.geofence.duration') + ' ' + fmt(value.min_dwell_s))
    const lat = t('ruleEditor.geofence.latitude')
    const lon = t('ruleEditor.geofence.longitude')
    if (value.shape === 'circle') {
      return [
        ...parts,
        lat + ' ' + fmt(value.lat),
        lon + ' ' + fmt(value.lon),
        t('ruleEditor.geofence.radius') + ' ' + fmt(value.radius_m) + ' m',
      ].join(' · ')
    }
    const rings: [number, number][][] = JSON.parse(value.polygon).coordinates
    return (
      <>
        {parts.join(' · ')}
        <span className="block max-h-40 overflow-y-auto tabular-nums">
          {rings.map((ring, index) => (
            <span className="block" key={index}>
              <strong>{index ? t('zoneEditor.holeItem', { index, count: ring.length - 1 }) : lat + ' ' + lon}</strong>{' '}
              {ring.map(([x, y]) => '(' + fmt(y) + '; ' + fmt(x) + ')').join(' → ')}
            </span>
          ))}
        </span>
      </>
    )
  }

  function condition(c: RuleCondition) {
    const def = findFieldDef(c.field)
    const label = def ? conditionFieldLabel(def, t, language, trigger) : t('automationRules.summary.unknownField')
    const value = c.value
    if (c.field === 'geofence')
      return (
        <>
          {label} {operatorLabel(c.op, t, c.field)} {geofence(value)}
        </>
      )
    let operand: string
    if (def?.reference && value != null) {
      if (isRecord(value) && 'segment_id' in value) {
        operand = formatConditionValue(
          { ...c, value: { ...value, segment_id: target(value.segment_id) } },
          t,
          language,
          options,
        )
      } else {
        operand = (Array.isArray(value) ? value : [value]).map(target).join(', ')
      }
    } else {
      operand = formatConditionValue(c, t, language, options)
    }
    return [label, operatorLabel(c.op, t, c.field), operand].filter(Boolean).join(' ')
  }

  function groups(items: RuleConditionGroup[]) {
    return items.map((group, i) => (
      <Fragment key={i}>
        {i > 0 && ' ' + logic('and') + ' '}
        {items.length > 1 && '('}
        {(group.conditions ?? []).map((c, j) => (
          <Fragment key={j}>
            {j > 0 && ' ' + logic(group.logic) + ' '}
            {condition(c)}
          </Fragment>
        ))}
        {items.length > 1 && ')'}
      </Fragment>
    ))
  }

  function action({ action, params }: RuleAction) {
    const label = actionLabel(action, t)
    let detail: string
    switch (action) {
      case 'webhook':
        detail = destination(params?.url) || unknown
        break
      case 'remove_tag':
      case 'add_tag':
        detail = target(params?.tag_id)
        break
      case 'run_task':
        detail = target(params?.schedule_id)
        break
      case 'set_gear':
        detail = target(params?.gear_id)
        break
      default:
        detail = formatActionParams(action, params, undefined, false, t, language)
    }
    return [label, detail].filter(Boolean).join(' · ')
  }

  function sensitiveAction(item: Record<string, unknown>) {
    const name = textValue(item.action)
    const areas = name === 'set_field' && legacyCountingAreas(item.field)
    const label = actionLabel(areas ? 'set_counting' : name, t)
    let detail = ''
    if (areas) {
      detail = countingAreaLabels(areas, t)
    } else if (name === 'webhook') {
      detail = destination(item.url) || unknown
    } else if (name === 'set_field' && textValue(item.field)) {
      detail = t(`automationRules.summary.fields.${textValue(item.field)}`, { defaultValue: unknown })
    }
    const hidden = item.redacted === true ? t('chatPage.confirm.preview.rule.hidden') : ''
    return [label, detail, hidden].filter(Boolean).join(' · ')
  }

  function branchPrefix(branch: RuleBranch) {
    return t(
      branch.type === 'if'
        ? 'automationRules.summary.if'
        : branch.type === 'else'
          ? 'automationRules.summary.else'
          : 'automationRules.summary.elseIf',
    )
  }
  function display(field: string, value: unknown, side?: 'before' | 'after') {
    if (field === 'trigger_event') {
      const key = textValue(value)
      return Object.hasOwn(TRIGGER_LABEL_KEYS, key)
        ? t(TRIGGER_LABEL_KEYS[key as AutomationRule['trigger_event']])
        : unknown
    }
    if (field === 'conditions_logic') return logic(value)
    if (typeof value === 'boolean') {
      if (field === 'is_active') return t(value ? 'common.active' : 'common.inactive')
      return t(value ? 'common.yes' : 'common.no')
    }
    if (value == null || (Array.isArray(value) && value.length === 0)) return t('chatPage.confirm.preview.rule.none')
    if (['actions', 'conditions', 'condition_groups', 'branches'].includes(field)) {
      const selectedLogic = side && logicChange ? logicChange[side] : conditionLogic
      const items = effectiveBranches({ [field]: value, conditions_logic: selectedLogic === 'or' ? 'or' : 'and' })
      if (!items?.length) return t('ruleEditor.unreadable')
      if (field === 'branches')
        return items.map((branch, i) => (
          <span className="block" key={i}>
            {branchPrefix(branch)} {groups(branch.condition_groups ?? [])} {t('automationRules.summary.then')}{' '}
            {(branch.actions ?? []).map(action).join(', ')}
          </span>
        ))
      if (field === 'actions') return items[0].actions.map(action).join(', ')
      return groups(items[0].condition_groups)
    }
    return typeof value === 'number' ? fmtNumber(value, {}, i18n.language) : textValue(value) || unknown
  }

  return (
    <div className="mt-2 min-w-0 space-y-3 rounded-lg bg-white/80 p-3 text-xs leading-5 text-neutral-800 [overflow-wrap:anywhere] dark:bg-neutral-950/60 dark:text-neutral-200">
      {warnings.length > 0 && (
        <div
          role="note"
          className="flex items-start gap-2 rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-amber-800 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-200"
        >
          <TriangleAlert className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
          <div>
            <p className="font-semibold">{t('chatPage.confirm.preview.rule.warning')}</p>
            <ul>
              {warnings.map((item, i) => (
                <li key={i}>{sensitiveAction(item)}</li>
              ))}
            </ul>
          </div>
        </div>
      )}
      <p className="text-sm font-semibold">{textValue(rule.name)}</p>
      <dl className="grid grid-cols-[minmax(0,1fr)_minmax(0,1fr)] gap-x-3">
        {['trigger_event', 'is_active', 'priority', 'stop_on_match', 'apply_retroactively'].map(field => (
          <div key={field} className="contents">
            <dt className="text-neutral-500 dark:text-neutral-400">{t(labels[field])}</dt>
            <dd>{display(field, field === 'apply_retroactively' ? reachesOlder || rule[field] : rule[field])}</dd>
          </div>
        ))}
      </dl>
      {reachesOlder && <p className="font-semibold">{t('chatPage.confirm.preview.rule.reachesOlder')}</p>}
      {branches?.map((branch, index) => (
        <div key={index} className="border-l-2 border-neutral-300 pl-3 dark:border-neutral-700">
          <p>
            <strong>{branchPrefix(branch)}</strong> {groups(branch.condition_groups ?? [])}
          </p>
          <ul>
            {(branch.actions ?? []).map((a, i) => (
              <li key={i}>
                <strong>{t('automationRules.summary.then')}</strong> {action(a)}
              </li>
            ))}
          </ul>
        </div>
      )) ?? <p>{t('ruleEditor.unreadable')}</p>}
      {typeof preview.activity_count === 'number' && (
        <div>
          <p>
            <strong>{t('chatPage.confirm.preview.rule.selectedActivities')}</strong>{' '}
            {fmtNumber(preview.activity_count, {}, i18n.language)}
          </p>
          <p>{t('chatPage.confirm.preview.rule.onlyMatching')}</p>
          {textValue(filter.from) && (
            <p>
              {t('chatPage.confirm.preview.rule.from')} {textValue(filter.from)}
            </p>
          )}
          {textValue(filter.to) && (
            <p>
              {t('chatPage.confirm.preview.rule.to')} {textValue(filter.to)}
            </p>
          )}
          {textValue(filter.sport_type) && <p>{sportLabel(textValue(filter.sport_type), null, { language })}</p>}
        </div>
      )}
      {changes.length > 0 && (
        <div className="space-y-2 border-t border-neutral-200 pt-2 dark:border-neutral-700">
          <h4 className="font-semibold">{t('chatPage.confirm.preview.rule.changes')}</h4>
          {changes.map((change, i) => {
            const field = textValue(change.field)
            if (!Object.hasOwn(labels, field)) return null
            return (
              <div key={i}>
                <p className="font-medium">{t(labels[field])}</p>
                <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 whitespace-pre-wrap">
                  <dt className="text-neutral-500 dark:text-neutral-400">
                    {t('chatPage.confirm.preview.rule.before')}
                  </dt>
                  <dd>{display(field, change.before, 'before')}</dd>
                  <dt className="text-neutral-500 dark:text-neutral-400">{t('chatPage.confirm.preview.rule.after')}</dt>
                  <dd>{display(field, change.after, 'after')}</dd>
                </dl>
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}
