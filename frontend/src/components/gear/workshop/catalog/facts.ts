import type { TFunction } from 'i18next'
import { localizeString } from '@/i18n/localizedString'
import { isSupportedLanguage, type SupportedLanguage } from '@/i18n/languages'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { optionSetOptions } from '@/lib/gearSchemaHelpers'
import type { LocalizedString, MeasurementDefault, PartDefaults, TaskDefault } from '@/lib/generatedGearSchema'
import { type GearCategoryScope, gearCategoryLabel } from '@/lib/gearSchemaTypes'
import { usageMetricLabels } from '@/lib/gearUsageMetrics'
import type { UnitFormatters } from '@/lib/useUnitFormatters'
import { fieldFormat, fieldKind } from '../editor/options'
import { careRule, measurementLimit } from '../maintenance/conditionText'
import { fieldValueText } from '../partFields'
import { defaultsForType } from './defaults'
import { type Kind, type Named, position, type Slot, type Template, title } from './model'
import { fmtNumber } from '@/lib/format'

/** What readable texts of catalog entries need. */
export interface FactContext {
  schema: EffectiveGearSchema
  language: SupportedLanguage
  t: TFunction
  units: UnitFormatters
}

/** One readable statement about a catalog entry. The key stays the same while its label or value changes. */
export interface Fact {
  key: string
  label: string
  value: string
}

const join = (parts: readonly (string | undefined | false)[]) => parts.filter(Boolean).join(' · ')

export function findEntry(schema: EffectiveGearSchema, kind: Kind, key: string): Named | undefined {
  return schema[kind]?.find(item => item.key === key)
}

function nameOf({ schema, language }: FactContext, kind: Kind, key: string | undefined) {
  const item = key ? findEntry(schema, kind, key) : undefined
  return item ? title(item, language) : ''
}

/** A maintenance rule of the catalog in words. */
export function taskRule(task: TaskDefault, { units, t }: FactContext) {
  return careRule(task, units, t)
}

function measurementRule(item: MeasurementDefault, { units, t }: FactContext) {
  return item.limit == null ? item.unit : measurementLimit(item, value => fmtNumber(value, {}, units.options.locale), t)
}

function rules(value: { measurements?: MeasurementDefault[]; tasks?: TaskDefault[] }, context: FactContext): Fact[] {
  const { t, language } = context
  return [
    ...(value.tasks ?? []).map(task => ({
      key: 'task/' + task.key,
      label: join([t('workshop.catalog.fact.task'), localizeString(task.labels, language)]),
      value: taskRule(task, context),
    })),
    ...(value.measurements ?? []).map(item => ({
      key: 'measurement/' + item.key,
      label: join([t('workshop.catalog.fact.measurement'), localizeString(item.labels, language)]),
      value: measurementRule(item, context),
    })),
  ]
}

function defaultValues(values: Record<string, unknown> | undefined, context: FactContext): Fact[] {
  const { schema, t, language } = context
  return Object.entries(values ?? {}).map(([key, value]) => {
    const field = schema.attributes.find(item => item.key === key)
    return {
      key: 'default/' + key,
      label: join([t('workshop.catalog.fact.default'), field && title(field, language)]),
      value: fieldValueText(value, field, set => optionSetOptions(schema, set), t, language),
    }
  })
}

/** The other positions of the template that a position excludes or is excluded by. */
function alternatives(template: Template, slot: Slot, { schema, language }: FactContext) {
  if (!slot.alternative) return []
  return (template.slots ?? [])
    .filter(other => other.key !== slot.key && other.alternative === slot.alternative)
    .map(other => position(other, schema, language))
}

function conditions(slot: Slot, { schema, language, t }: FactContext) {
  return (slot.when ?? []).map(condition => {
    const field = schema.attributes.find(item => item.key === condition.ref)
    const options = optionSetOptions(schema, field?.optionSetKey)
    const names = (keys: readonly string[] | undefined) =>
      (keys ?? []).flatMap(key => options.find(option => option.key === key) ?? []).map(o => optionName(o, language))
    const values = names(condition.values).join(', ')
    const optional = names(condition.optionalValues).join(', ')
    return t(optional ? 'workshop.catalog.fact.whenOptional' : 'workshop.catalog.fact.when', {
      field: field ? title(field, language) : t('workshop.catalog.unknownField'),
      values,
      optional,
    })
  })
}
const optionName = (option: { labelDe: string; labels?: LocalizedString }, language: SupportedLanguage) =>
  localizeString(option.labels, language) || option.labelDe

/** What a position adds to its name: the part type, what it excludes, when it applies and which care it brings. */
export function positionFacts(template: Template, slot: Slot, context: FactContext) {
  const { schema, language, t } = context
  const type = nameOf(context, 'componentTypes', slot.componentType)
  const name = position(slot, schema, language)
  const others = alternatives(template, slot, context)
  const own = slot.tasks ?? []
  const inherited = (defaultsForType(schema, slot.componentType).tasks ?? []).filter(
    task => !own.some(item => item.key === task.key),
  )
  return {
    name,
    type: type === name ? '' : type,
    alternatives: others.length ? t('workshop.catalog.fact.either', { others: others.join(', ') }) : '',
    conditions: conditions(slot, context),
    multiple: slot.multiple ? t('workshop.catalog.fact.multiple') : '',
    tasks: [...own, ...inherited].map(task => ({
      key: task.key,
      name: localizeString(task.labels, language),
      rule: taskRule(task, context),
    })),
  }
}

function slotFact(template: Template, slot: Slot, context: FactContext): Fact {
  const { schema, language, t } = context
  const facts = positionFacts(template, slot, context)
  const names = (keys: readonly string[] | undefined) =>
    (keys ?? [])
      .flatMap(key => template.slots?.find(other => other.key === key) ?? [])
      .map(other => position(other, schema, language))
      .join(', ')
  const closed = names(slot.requiresClosed)
  const nested = nameOf(context, 'templates', slot.template)
  const inner = schema.templates?.find(item => item.key === slot.template)
  const omits = (slot.omits ?? [])
    .flatMap(key => inner?.slots?.find(other => other.key === key) ?? [])
    .map(other => position(other, schema, language))
    .join(', ')
  const sides = Object.entries(slot.projects ?? {}).flatMap(([local, outer]) => {
    const child = inner?.slots?.find(other => other.key === local)
    const direct = names([outer])
    return child && direct ? `${position(child, schema, language)} = ${direct}` : []
  })
  const speed = nameOf(context, 'attributes', slot.speedAttribute)
  return {
    key: 'slot/' + slot.key,
    label: join([t('workshop.editor.slot'), facts.name]),
    value:
      join([
        facts.type || nameOf(context, 'componentTypes', slot.componentType),
        slot.group && localizeString(template.groups?.[slot.group], language),
        nested && `${t('workshop.editor.template')}: ${nested}`,
        omits && t('workshop.catalog.fact.without', { positions: omits }),
        sides.join(', '),
        facts.multiple,
        facts.alternatives,
        closed && `${t('workshop.catalog.closure')}: ${closed}`,
        speed && `${t('workshop.catalog.speed')}: ${speed}`,
        ...facts.conditions,
        ...[...defaultValues(slot.attributeDefaults, context), ...rules(slot, context)].map(
          fact => `${fact.label}: ${fact.value}`,
        ),
      ]) || '–',
  }
}

function names(label: string, key: string, values: readonly (string | undefined)[]): Fact[] {
  const list = values.filter(Boolean)
  return list.length ? [{ key, label, value: list.join(', ') }] : []
}

function partFacts(value: PartDefaults, context: FactContext): Fact[] {
  const { t, language, schema } = context
  const text = (key: string, label: string, value: string | undefined): Fact[] =>
    value ? [{ key, label: t(label), value }] : []
  return [
    ...text('behavior', 'workshop.catalog.behavior', value.behavior && t('workshop.catalog.' + value.behavior)),
    ...text('quantity', 'workshop.catalog.quantity', nameOf(context, 'attributes', value.quantityAttribute)),
    ...text('source', 'workshop.catalog.source', nameOf(context, 'gearTypes', value.sourceGearType)),
    ...names(
      t('workshop.catalog.scopes'),
      'scopes',
      (value.scopes ?? []).map(scope => gearCategoryLabel(scope as GearCategoryScope, language)),
    ),
    ...text('speed', 'workshop.catalog.speed', nameOf(context, 'attributes', value.speedAttribute)),
    ...text(
      'rotation',
      'workshop.catalog.rotation',
      localizeString(value.measurements?.find(item => item.key === value.rotationMeasurement)?.labels, language) ||
        value.rotationMeasurement,
    ),
    ...text(
      'icon',
      'workshop.catalog.icon',
      value.icon &&
        nameOf(context, 'componentTypes', schema.componentTypes?.find(c => c.workshop?.icon === value.icon)?.key),
    ),
    ...names(
      t('workshop.catalog.synonyms'),
      'synonyms',
      (value.synonyms ?? []).map(item => localizeString(item, language)),
    ),
    ...metricFacts(value.metrics, context),
    ...rules(value, context),
  ]
}

function metricFacts(keys: string[] | undefined, { t }: FactContext) {
  return names(
    t('workshop.catalog.metrics'),
    'metrics',
    (keys ?? [])
      .map(key => key in usageMetricLabels && t(usageMetricLabels[key as keyof typeof usageMetricLabels]))
      .map(name => name || undefined),
  )
}

/** What the account's own layer says about an entry, as readable statements. */
export function entryFacts(kind: Kind, key: string, context: FactContext): Fact[] {
  const { schema, language, t } = context
  const personal = schema.personal ?? {}
  const own = personal[kind]?.find(item => item.key === key)
  const fields = (keys: readonly string[]) =>
    names(
      t('workshop.catalog.attributes'),
      'fields',
      [...new Set(keys)].map(field => nameOf(context, 'attributes', field) || t('workshop.catalog.unknownField')),
    )
  const inherits = (parent: string | undefined) =>
    names(t('workshop.catalog.inherits'), 'inherits', [nameOf(context, kind, parent)])
  const translations = Object.entries(own?.labels ?? {}).flatMap(([code, text]) =>
    text && isSupportedLanguage(code) && code !== language ? `${code}: ${text}` : [],
  )
  const name = own
    ? [
        { key: 'name', label: t('gearPages.form.name'), value: title(own, language) },
        ...(new Set(Object.values(own.labels ?? {}).filter(Boolean)).size > 1
          ? names(t('workshop.catalog.translations'), 'translations', translations)
          : []),
      ]
    : []
  if (kind === 'componentTypes') {
    const type = personal.componentTypes?.find(item => item.key === key)
    const overlay = personal.componentOverrides?.[key]
    return [
      ...name,
      ...inherits(type?.parentKey),
      ...fields([...(type?.attributeKeys ?? []), ...(overlay?.attributeKeys ?? [])]),
      ...defaultValues(overlay?.attributeDefaults, context),
      ...partFacts(overlay?.workshop ?? type?.workshop ?? {}, context),
    ]
  }
  if (kind === 'gearTypes') {
    const type = personal.gearTypes?.find(item => item.key === key)
    const overlay = personal.gearOverrides?.[key]
    const role = schema.assignmentRoles.find(item => item.key === type?.defaultAssignmentRoleKey)
    return [
      ...name,
      ...inherits(type?.parentKey),
      ...names(t('workshop.catalog.scope'), 'scope', [
        type?.scope ? gearCategoryLabel(type.scope as GearCategoryScope, language) : undefined,
      ]),
      ...names(t('workshop.catalog.assignment'), 'role', [role && optionName(role, language)]),
      ...fields([...(type?.attributeKeys ?? []), ...(overlay?.attributeKeys ?? [])]),
      ...defaultValues(overlay?.attributeDefaults, context),
    ]
  }
  if (kind === 'templates') {
    const template = personal.templates?.find(item => item.key === key)
    if (!template) return []
    return [
      ...name,
      ...names(t('workshop.catalog.target'), 'target', [
        nameOf(context, 'gearTypes', template.gearType) || nameOf(context, 'componentTypes', template.componentType),
      ]),
      ...names(
        t('workshop.catalog.inputs'),
        'inputs',
        (template.attributeKeys ?? []).map(field => nameOf(context, 'attributes', field)),
      ),
      ...names(
        t('workshop.catalog.groups'),
        'groups',
        Object.values(template.groups ?? {}).map(group => localizeString(group, language)),
      ),
      ...metricFacts(template.metrics, context),
      ...rules(template, context),
      ...(template.slots ?? []).map(slot => slotFact(template, slot, context)),
    ]
  }
  const field = schema.attributes.find(item => item.key === key)
  if (!field) return []
  const set = field.optionSetKey
  const options = set
    ? [...(personal.optionSets?.find(item => item.key === set)?.options ?? []), ...(personal.optionValues?.[set] ?? [])]
    : []
  const depends = own && 'showWhen' in own ? own.showWhen : undefined
  return [
    ...name,
    ...(own
      ? [
          {
            key: 'kind',
            label: t('workshop.catalog.fieldType'),
            value: join([
              fieldKind(field.valueType, t),
              (field.valueType === 'unit_number' || !!field.subfields?.length) &&
                fieldFormat(schema, field, language, t),
            ]),
          },
        ]
      : []),
    ...names(
      t('workshop.catalog.fact.options'),
      'options',
      options.map(option => optionName(option, language)),
    ),
    ...names(t('workshop.catalog.visibility'), 'visibility', [
      depends &&
        [
          nameOf(context, 'attributes', depends.field),
          optionSetOptions(schema, schema.attributes.find(item => item.key === depends.field)?.optionSetKey)
            .filter(option => option.key === depends.value)
            .map(option => optionName(option, language))
            .join(),
        ].join(' = '),
    ]),
  ]
}
