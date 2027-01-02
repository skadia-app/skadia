import type { WorkshopChange, ServiceTask } from '@/api/workshop'
import type { Attribute, MeasurementDefault, TaskDefault, TaskCondition } from '@/lib/generatedGearSchema'
import { gearSchemaLabel, optionSetOptions, validUnitNumber } from '@/lib/gearSchemaHelpers'
import { deepEqual } from '@/lib/deepEqual'
import { remoteFunctionsOf, remoteFunctionsKey, withExplicitRemoteFunctions } from '../editor/remoteValues'
import { localizeString } from '@/i18n/localizedString'
import { parseLegacyId } from '../legacyReference'
import { defaultsForType } from '../catalog/defaults'
import { technicalFields, withRecorded } from '../editor/catalog'
import { resolveChangeTime } from '../changeTimeValue'
import { taskStartOrigin } from '../maintenance/commands'
import { warningPercent } from '../maintenance/condition'
import { measurementSeries } from '../maintenance/measurementPresets'
import type { Decisions, Rule, Series, TransferInput } from './types'

export type Origin = 'prior' | 'current' | 'template' | 'type'
export interface Suggestion<T> {
  origin: Origin
  value: T
  enabled: boolean
}
export interface Decision<T> {
  id: string
  name: string
  options: Suggestion<T>[]
  choice: string
  selected?: Suggestion<T>
}
export interface TaskDecision extends Decision<Rule> {
  match?: ServiceTask
  possible?: ServiceTask[]
  replace?: boolean
  /** Where the count of a new task begins: when it was last done, else with this change. */
  start?: string
}
interface FieldDecision extends Decision<unknown> {
  field: Attribute
}
export interface MeasureDecision extends Decision<Series> {
  replace?: boolean
  incompatible?: boolean
}
/**
 * What a confirmation is about: this source replacing this recorded rule. With another source or another recorded rule
 * it has to be given again.
 */
export function confirmationOf(item: TaskDecision | MeasureDecision) {
  return [item.id, item.choice, 'match' in item && item.match?.id].filter(Boolean).join('/')
}
const canonical = (conditions: TaskCondition[] = []) => conditions.map(c => [c.metric, c.limit, c.lead ?? 0]).sort()
export function sameRule(a: Rule, b: Rule) {
  return (
    warningPercent(a.warningPercent) === warningPercent(b.warningPercent) &&
    deepEqual(canonical(a.conditions), canonical(b.conditions))
  )
}
function sameSeries(a: Series, b: Series) {
  return a.unit === b.unit && a.direction === b.direction && a.limit === b.limit
}
function decision<T>(
  state: Decisions,
  id: string,
  name: string,
  options: Suggestion<T>[],
  same: (a: T, b: T) => boolean,
): Decision<T> {
  const active = options.filter(o => o.enabled)
  const requested = state.choices?.[id]
  const current = active.find(o => o.origin === 'current')
  const conflict = active.some(o => !same(o.value, active[0].value))
  const choice =
    requested && (requested === 'none' || active.some(o => o.origin === requested))
      ? requested
      : current
        ? 'current'
        : conflict
          ? ''
          : (active[0]?.origin ?? 'none')
  return { id, name, options, choice, selected: active.find(o => o.origin === choice) }
}
function lastDone(input: TransferInput, date?: string) {
  if (!date) return undefined
  const day = resolveChangeTime({ mode: 'dateOnly', date }, { zone: input.zone }, new Date(input.at))
  return day.ok ? day.at : undefined
}
function taskChange(input: TransferInput, rule: Rule, match?: ServiceTask, start?: string): WorkshopChange {
  const legacy = match && parseLegacyId(match.id)
  const task = {
    ...rule,
    key: match?.key || rule.key,
    name: match?.name ?? rule.name,
    start: match?.start ?? start ?? input.at,
    ...taskStartOrigin(match ?? (start ? 'stated' : 'default')),
    zone: match?.zone ?? input.zone,
  }
  return {
    kind: 'service',
    target: input.target,
    at: input.operations?.find(o => o.id === match?.operationId)?.at ?? task.start,
    supersedes: match?.operationId,
    data: { service: { task, legacy } },
  }
}
function validTechnical(field: Attribute, value: unknown, input: TransferInput): boolean {
  if (value == null) return false
  if (field.valueType === 'unit_number') return validUnitNumber(field, value)
  if (['string', 'boolean', 'number'].includes(field.valueType)) return typeof value === field.valueType
  if (field.valueType === 'enum' || field.valueType === 'multi_enum') {
    const options = optionSetOptions(input.schema, field.optionSetKey)
    const values = field.valueType === 'enum' ? [value] : value
    return Array.isArray(values) && values.every(v => options.some(o => o.key === v))
  }
  if (field.valueType === 'object' || field.valueType === 'geometry')
    return (
      typeof value === 'object' &&
      Object.entries(value).every(([key, v]) => {
        const child = field.subfields?.find(s => s.key === key)
        return !!child && validTechnical(child, v, input)
      })
    )
  return typeof value === 'string'
}
/** A selection made for an installation belongs to its move, so undoing that
 * move also undoes the selection. Other technical edits keep their own date. */
function installationFields(input: TransferInput, fields: Record<string, unknown>) {
  const attributes = withExplicitRemoteFunctions(fields)
  const prior = input.existing?.identity?.attributes?.[remoteFunctionsKey]
  const selected = attributes[remoteFunctionsKey]
  if (!input.mounting || !input.existing || !Array.isArray(selected) || deepEqual(selected, prior))
    return { attributes }
  if (prior === undefined) delete attributes[remoteFunctionsKey]
  else attributes[remoteFunctionsKey] = prior
  return { attributes, remoteFunctions: remoteFunctionsOf({ attributes: fields }) }
}

/** Resolve technical values before building maintenance changes. */
function transferFields(input: TransferInput, state: Decisions, templateFields: boolean) {
  const { schema, existing, source, target, identity, language, slot } = input
  const allowed = target.kind === 'part' ? technicalFields(withRecorded(schema, existing, identity), identity) : []
  const attributes = { ...identity.attributes }
  const fields: FieldDecision[] = []
  const omitted = new Set<string>()
  let blocked = false
  const priorFields = source?.attributes ?? source?.identity?.attributes ?? {}
  const selectedFields = new Set(state.sourceFields)
  const keys = new Set([...Object.keys(slot?.attributeDefaults ?? {}), ...Object.keys(priorFields)])
  for (const key of keys) {
    if (key === 'serial_number') continue
    const field = allowed.find(f => f.key === key)
    const options: Suggestion<unknown>[] = []
    const add = (origin: Origin, value: unknown, enabled: boolean) => {
      if (value == null) return
      if (!field || !validTechnical(field, value, input)) {
        const def = source?.identity?.fields?.[key] ?? schema.attributes.find(f => f.key === key)
        omitted.add(def ? gearSchemaLabel(def, language) : key)
        return
      }
      options.push({ origin, value, enabled })
    }
    if (key !== remoteFunctionsKey) add('prior', priorFields[key], selectedFields.has(key))
    add('template', slot?.attributeDefaults?.[key], templateFields)
    if (!field || !options.length) continue
    if (attributes[key] != null) options.push({ origin: 'current', value: attributes[key], enabled: true })
    const item = decision(state, 'field:' + key, gearSchemaLabel(field, language), options, deepEqual)
    const requested = options.find(o => o.origin === 'prior' && o.enabled)
    if (requested && !state.choices?.[item.id] && !options.some(o => o.origin === 'template' && o.enabled)) {
      item.choice = 'prior'
      item.selected = requested
    }
    fields.push({ ...item, field })
    if (!item.choice) blocked = true
    if (item.selected) attributes[key] = item.selected.value
  }
  return { attributes, fields, omitted, blocked }
}

/** Whether another part can continue the task. The API applies the same rule, see intervalTransfer.test.ts. */
export const recurring = (t: ServiceTask) => !t.oneOff && !t.date && !!t.conditions?.length && !t.invalidDefinition

type TaskSources = Required<Pick<Decisions, 'templateTasks' | 'typeTasks' | 'priorTasks'>>

/** Collect rules in precedence order and resolve the correspondence of old rules to catalog rules. */
function taskSuggestions(
  input: TransferInput,
  state: Decisions,
  typeDefaults: TaskDefault[] | undefined,
  { templateTasks, typeTasks, priorTasks }: TaskSources,
  current: ServiceTask[],
) {
  const { source, template, slot, language } = input
  const omitted = new Set<string>()
  let blocked = false
  const oldTasks = source?.care?.definitions ?? []
  const groups = new Map<string, Suggestion<Rule>[]>()
  function addRule(key: string, origin: Origin, value: Rule, enabled: boolean) {
    const group = groups.get(key) ?? []
    const next = { origin, value, enabled }
    const previous = group.findIndex(item => item.origin === origin)
    if (previous >= 0) group[previous] = next
    else group.push(next)
    groups.set(key, group)
  }
  function addDefaults(items: TaskDefault[] | undefined, origin: Origin, enabled: boolean) {
    for (const t of items ?? [])
      addRule(
        t.key,
        origin,
        {
          key: t.key,
          name: localizeString(t.labels, language),
          conditions: t.conditions,
          warningPercent: t.warningPercent,
        },
        enabled,
      )
  }
  addDefaults(template?.tasks, 'template', templateTasks)
  addDefaults(slot?.tasks, 'template', templateTasks)
  addDefaults(typeDefaults, 'type', typeTasks)
  const links: { task: ServiceTask; options: Rule[] }[] = []
  const linked = new Set<string>()
  for (const task of oldTasks) {
    if (!recurring(task)) {
      omitted.add(task.name)
      continue
    }
    let key = task.key
    if (priorTasks && (!key || !groups.has(key)) && (!key || !current.some(t => t.key === key))) {
      const options = Array.from(groups.values()).flatMap(items => {
        const active = items.find(v => v.origin !== 'prior' && v.enabled)
        return active ? [active.value] : []
      })
      if (options.length) {
        links.push({ task, options })
        const link = state.links?.[task.id]
        if (!link) {
          blocked = true
          continue
        }
        if (link === 'none') continue
        if (link !== 'new') {
          if (!options.some(o => o.key === link) || linked.has(link)) {
            blocked = true
            continue
          }
          linked.add(link)
          key = link
        }
      }
    }
    addRule(
      key || 'unkeyed:' + task.id,
      'prior',
      { name: task.name, key, conditions: task.conditions, warningPercent: task.warningPercent },
      priorTasks,
    )
  }
  return { groups, links, omitted, blocked }
}

/** Match and apply the chosen recurring rules without losing the recorded task start. */
function transferTasks(
  input: TransferInput,
  state: Decisions,
  typeDefaults: TaskDefault[] | undefined,
  sources: TaskSources,
) {
  const current = (input.existing?.care?.definitions ?? []).filter(recurring)
  const {
    groups,
    links,
    omitted,
    blocked: unresolvedLinks,
  } = taskSuggestions(input, state, typeDefaults, sources, current)
  const tasks: TaskDecision[] = []
  const changes: WorkshopChange[] = []
  let blocked = unresolvedLinks
  const used = new Set<string>()
  for (const [key, options] of groups) {
    const id = 'task:' + key
    const fixed = current.find(t => t.key && t.key === key)
    const possible =
      !fixed && options.some(o => o.enabled)
        ? current.filter(t => !t.key || !groups.get(t.key)?.some(o => o.enabled))
        : []
    const mapping = state.matches?.[id]
    const match = fixed ?? possible.find(t => t.id === mapping)
    if (match) options.push({ origin: 'current', value: match, enabled: true })
    const item: TaskDecision = { ...decision(state, id, options[0].value.name, options, sameRule), match, possible }
    tasks.push(item)
    if (!item.choice || (item.choice !== 'none' && possible.length && !match && mapping !== 'new')) blocked = true
    if (!item.selected || item.choice === 'current') continue
    const proposed = item.selected.value
    if (match) {
      if (used.has(match.id)) blocked = true
      used.add(match.id)
      if (sameRule(match, proposed)) continue
      item.replace = true
      if (
        !state.confirmed?.includes(confirmationOf(item)) ||
        match.unknownStart ||
        (!match.operationId && !parseLegacyId(match.id))
      ) {
        blocked = true
        continue
      }
    }
    if (!match) item.start = lastDone(input, state.lastDone?.[id])
    changes.push(taskChange(input, proposed, match, item.start))
  }
  return { tasks, links, changes, omitted, blocked }
}

/** Measurement series have their own compatibility and replacement decisions. */
function transferMeasurements(
  input: TransferInput,
  state: Decisions,
  typeDefaults: MeasurementDefault[] | undefined,
  measurements: boolean,
) {
  const { existing, slot, language, target } = input
  const series: MeasureDecision[] = []
  const changes: WorkshopChange[] = []
  let blocked = false
  const metrics = new Map<string, Suggestion<Series>[]>()
  function addMeasurements(items: MeasurementDefault[] | undefined, origin: Origin) {
    for (const m of items ?? []) {
      const prev = metrics.get(m.key) ?? []
      metrics.set(m.key, [...prev, { origin, value: measurementSeries(m, language), enabled: measurements }])
    }
  }
  addMeasurements(slot?.measurements, 'template')
  addMeasurements(typeDefaults, 'type')
  for (const [key, options] of metrics) {
    const current = existing?.care?.series?.find(m => m.key === key)
    if (current) options.push({ origin: 'current', value: current, enabled: true })
    const item: MeasureDecision = decision(state, 'measure:' + key, options[0].value.name, options, sameSeries)
    series.push(item)
    if (!item.choice) blocked = true
    if (!item.selected || item.choice === 'current') continue
    const proposed = item.selected.value
    if (current) {
      if (sameSeries(current, proposed)) continue
      item.replace = true
      item.incompatible = proposed.unit !== current.unit || !current.operationId
      if (item.incompatible || !state.confirmed?.includes(confirmationOf(item))) {
        blocked = true
        continue
      }
    }
    changes.push({
      kind: 'service',
      target,
      at: input.operations?.find(o => o.id === current?.operationId)?.at ?? input.at,
      supersedes: current?.operationId,
      data: { service: { series: proposed } },
    })
  }
  return { series, changes, blocked }
}

export function transfer(input: TransferInput, state: Decisions = {}) {
  const { schema, target, identity, existing } = input
  const type = target.kind === 'part' ? defaultsForType(schema, identity.typeKey) : {}
  const choices = {
    priorTasks: state.priorTasks ?? !!input.copyIntervals,
    templateFields: state.templateFields ?? !existing,
    templateTasks: state.templateTasks ?? !existing,
    typeTasks: state.typeTasks ?? !existing,
    measurements: state.measurements ?? !existing,
  }
  const technical = transferFields(input, state, choices.templateFields)
  const maintenance = transferTasks(input, state, type.tasks, choices)
  const measurement = transferMeasurements(input, state, type.measurements, choices.measurements)
  for (const name of maintenance.omitted) technical.omitted.add(name)
  return {
    input,
    fields: technical.fields,
    tasks: maintenance.tasks,
    links: maintenance.links,
    series: measurement.series,
    changes: [...maintenance.changes, ...measurement.changes],
    // A field cleared in the form is left out, which removes its value.
    ...installationFields(input, technical.attributes),
    blocked: technical.blocked || maintenance.blocked || measurement.blocked,
    omitted: [...technical.omitted],
    ...choices,
  }
}
export type TransferResult = ReturnType<typeof transfer>

/**
 * The transfer of a part whose form offers no choice, e.g. a fill renewed along with its assembly: the same
 * suggestions apply as in the form. Where the form would have to ask, the recorded intervals win over them.
 */
export function transferUnasked(input: TransferInput): TransferResult {
  const result = transfer(input)
  if (!result.blocked) return result
  if (result.links.length) return transfer(input, { templateTasks: false, typeTasks: false })
  const open = [...result.tasks, ...result.series].filter(item => !item.choice)
  const choices = open.map(item => {
    const origins = item.options.flatMap(option => (option.enabled ? option.origin : []))
    return [item.id, origins.includes('prior') ? 'prior' : origins[0]]
  })
  return transfer(input, { choices: Object.fromEntries(choices) })
}
