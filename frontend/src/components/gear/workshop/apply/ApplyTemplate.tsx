import { useId, useState, type FormEvent, type ReactNode } from 'react'
import { CornerDownRight } from 'lucide-react'
import type { WorkshopChange, WorkshopOperation, WorkshopRow, WorkshopTarget } from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { useGearSchemaQuery } from '@/lib/gearSchema'
import { useAuthSessionRevision } from '@/lib/authSession'
import {
  gearTypeAttributes,
  offered,
  optionSetOptions,
  componentTypeAttributes,
  componentTypeMap,
  holdsParts,
} from '@/lib/gearSchemaHelpers'
import type { ComponentType, GearType } from '@/lib/generatedGearSchema'
import RecursiveSubfieldRenderer from '@/components/gear/RecursiveSubfieldRenderer'
import { Choice, grid, Section, SelectField, rowTitle, useRowTitles, VolumeField } from '../editor/fields'
import { reportInvalidField, revealField } from '../../formValidity'
import { fieldClass, FormActions, inputClass, linkButtonClass, mutedClass, secondaryClass } from '../controls'
import { path } from '../editor/catalog'
import { bikePositionLabel } from '../partPresentation'
import { RemoteFunctionField } from '../editor/remoteFunctions'
import { remoteFunctionsKey, remoteFunctionsOf } from '../editor/remoteValues'
import { BikeSide } from '../editor/PositionFields'
import { type Icon, type Template, title } from '../catalog/model'
import { useLabels } from '../catalog/controls'
import { applies, planApplication, staysEmpty, type Node } from './plan'
import { deepEqual } from '@/lib/deepEqual'
import { hasTransfers, Transfers } from './Transfers'
import { type Picks, type PickSlot, switchMode } from './types'
import { Summary } from './Summary'
import { positionFacts } from '../catalog/facts'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { targetKey } from '../rows'
import { LoadFailed, Loading } from '../readState'

export interface ApplyTemplateProps {
  template?: Template
  target?: WorkshopRow
  equipment: readonly WorkshopRow[]
  inventory: readonly WorkshopRow[]
  operations?: readonly WorkshopOperation[]
  at: string
  zone: string
  renderTime: () => ReactNode
  /** The inventory of the chosen time is still being read. */
  waiting?: boolean
  /** `target` is the existing equipment or assembly the template is applied to. */
  onReview: (changes: WorkshopChange[], target?: WorkshopTarget) => void
  onCancel: () => void
  pending?: boolean
  /** The target was just created without parts: its fixed positions start as new parts. */
  fresh?: boolean
  PartIcon?: Icon
}
interface Options {
  node: Node
  schema: EffectiveGearSchema
  update: (patch: PickSlot) => void
}

/** The fields the template asks for and the other technical fields of the part or equipment. */
function inputFields(node: Node, schema: EffectiveGearSchema) {
  const values = node.transfer?.input.identity.attributes ?? {}
  const typeKey = node.identity?.typeKey
  if (!typeKey) return { values, extras: [], technical: [] }
  const inputs = node.template?.attributeKeys ?? []
  const extras = schema.attributes.filter(a => inputs.includes(a.key) && a.key !== 'serial_number')
  const technical = (
    node.target?.kind === 'gear'
      ? gearTypeAttributes(schema, typeKey, values)
      : componentTypeAttributes(schema, typeKey, values)
  ).filter(a => !inputs.includes(a.key) && a.key !== 'serial_number')
  return { values, extras, technical }
}
function Inputs({ node, schema, update }: Options) {
  const prefix = useId()
  const { t } = useLabels()
  const { values, extras, technical } = inputFields(node, schema)
  const change = (key: string, value: unknown) => update({ attributes: { ...node.pick.attributes, [key]: value } })
  function render(fields: typeof extras) {
    return (
      <div className={grid}>
        <RecursiveSubfieldRenderer
          subfields={fields.filter(field => field.key !== remoteFunctionsKey)}
          prefix={prefix}
          depth={0}
          values={values}
          resolveOptions={key => optionSetOptions(schema, key)}
          onChange={change}
        />
        {fields.some(field => field.key === remoteFunctionsKey) && (
          <RemoteFunctionField
            schema={schema}
            value={remoteFunctionsOf({ attributes: values })}
            onChange={next => change(remoteFunctionsKey, next)}
          />
        )}
      </div>
    )
  }
  return (
    <>
      {extras.length > 0 && (
        <fieldset className="min-w-0 space-y-2">
          <legend className="font-medium">{t('workshop.catalog.inputs')}</legend>
          {render(extras)}
        </fieldset>
      )}
      {technical.length > 0 && <Section title={t('workshop.editor.technical')}>{render(technical)}</Section>}
    </>
  )
}
/** What an assembled position needs before it can be applied; the other details have defaults. */
function Required({ node, update }: Omit<Options, 'schema'>) {
  const { t } = useLabels()
  const { mode, pick, fill } = node
  return (
    <>
      {fill && mode === 'new' && <VolumeField value={pick} onChange={update} />}
      {node.needsClosure && (
        <Choice checked={!!pick.closed} onChange={closed => update({ closed })}>
          {t('workshop.editor.closed')}
        </Choice>
      )}
    </>
  )
}
function Details({ node, schema, update }: Options) {
  const { t } = useLabels()
  const { mode, pick } = node
  return (
    <>
      {mode === 'new' && (
        <label className={fieldClass}>
          {t('gearPages.form.name')}
          <input
            className={inputClass}
            value={pick.name ?? node.title}
            onChange={e => update({ name: e.target.value })}
          />
        </label>
      )}
      <Inputs node={node} schema={schema} update={update} />
      {node.transfer && (
        <Transfers result={node.transfer} value={pick.decisions ?? {}} onChange={decisions => update({ decisions })} />
      )}
    </>
  )
}
/** The details of a position, closed while the defaults are enough. */
function SlotDetails(options: Options) {
  const { t } = useLabels()
  const { node, schema } = options
  const { identity, transfer, mode } = node
  if (!identity) return null
  const { extras, technical } = inputFields(node, schema)
  if (mode !== 'new' && !extras.length && !technical.length && !(transfer && hasTransfers(transfer))) return null
  return (
    <Section
      title={t('workshop.apply.details')}
      summary={mode === 'new' && identity.name !== node.title ? identity.name : undefined}
      open={!!transfer?.blocked || !identity.name}
    >
      <Details {...options} />
    </Section>
  )
}
function SlotEditor({
  schema,
  node,
  picks,
  change,
  inventory,
  rivals,
  selectId,
  onGo,
  PartIcon,
  parts,
  trouble,
}: {
  schema: EffectiveGearSchema
  node: Node
  /** The positions inside this assembly. */
  parts: { nodes: Node[]; content: ReactNode }
  /** Something about a position inside this assembly keeps the template from being applied. */
  trouble: boolean
  /** Other positions whose parts need the same place. */
  rivals: Node[]
  selectId: string
  onGo: (node: Node) => void
  picks: Picks
  change: (p: Picks) => void
  inventory: readonly WorkshopRow[]
  PartIcon?: Icon
}) {
  const { t, local, language } = useLabels()
  const units = useUnitFormatters()
  const { id, occupant, mode, pick, candidates, available, slot, depth } = node
  const update = (patch: PickSlot) => change({ ...picks, [id]: { ...pick, ...patch } })
  const descendants = Object.keys(picks).filter(key => key.startsWith(id + '/') && picks[key].mode !== 'skip')
  const group = slot?.group && local(node.parent?.template?.groups?.[slot.group])
  const excluded = available === 'excluded'
  const facts =
    slot && node.parent?.template
      ? positionFacts(node.parent.template, slot, { schema, language, t, units })
      : undefined
  const notes = [
    [facts?.alternatives, ...(facts?.conditions ?? [])].filter(Boolean).join(' · '),
    // Once a part is chosen, its rules are listed with their sources.
    ...(mode === 'skip' ? (facts?.tasks ?? []).map(task => `${task.name}: ${task.rule}`) : []),
  ].filter(Boolean)
  const name = [node.parent?.slot ? undefined : group, node.label].filter(Boolean).join(' · ')
  const active = mode !== 'skip' && mode !== 'store'
  const item = occupant
    ? [rowTitle(occupant), !node.additional && bikePositionLabel(occupant.at.bikePosition, language)]
        .filter(Boolean)
        .join(' · ')
    : ''
  // A part inside an assembly is named with the assembly holding it, e.g. the tyre with its wheel.
  const named = (rows: readonly WorkshopRow[]) =>
    rows
      .map(row => {
        const assembly = row.at.parentId && inventory.find(p => p.target.id === row.at.parentId)
        return assembly
          ? t('workshop.apply.inAssembly', { part: rowTitle(row), assembly: assembly.name })
          : rowTitle(row)
      })
      .join(', ')
  return (
    <div
      className={
        'min-w-0 space-y-3 border-t border-neutral-200 py-3 dark:border-neutral-700 ' +
        (depth > 1 ? 'ml-3 border-l pl-3 sm:ml-6' : '')
      }
    >
      <div className={grid + ' items-center'}>
        <div className="min-w-0">
          <h4 className="flex items-center gap-2 font-medium">
            {depth > 1 && <CornerDownRight aria-hidden className="size-4 shrink-0" />}
            {PartIcon && <PartIcon typeKey={slot?.componentType} types={componentTypeMap(schema)} />}
            {name}
          </h4>
          {occupant && <p className={mutedClass}>{item}</p>}
          {node.sharing.map(row => (
            <p className={mutedClass} key={row.target.id}>
              {[rowTitle(row), !node.additional && bikePositionLabel(row.at.bikePosition, language)]
                .filter(Boolean)
                .join(' · ')}
            </p>
          ))}
          {!occupant && node.nested.length > 0 && (
            <p className={mutedClass}>{t('workshop.apply.nested', { names: named(node.nested) })}</p>
          )}
          {!occupant && node.unplaced.length > 0 && (
            <p className={mutedClass}>
              {t('workshop.apply.unplaced', { count: node.unplaced.length, names: named(node.unplaced) })}
            </p>
          )}
          {available !== 'offered' && <p className={mutedClass}>{t('workshop.apply.' + available)}</p>}
          {notes.map(note => (
            <p key={note} className={mutedClass}>
              {note}
            </p>
          ))}
        </div>
        <select
          id={selectId}
          aria-label={name}
          className={inputClass}
          value={mode}
          onChange={e =>
            change({ ...picks, [id]: switchMode(pick, mode, e.target.value as NonNullable<PickSlot['mode']>) })
          }
        >
          {occupant ? (
            <option value="keep">{t('workshop.apply.keep')}</option>
          ) : (
            <option value="skip">{t('workshop.apply.skip')}</option>
          )}
          <option value="new" disabled={excluded}>
            {t('workshop.apply.new')}
          </option>
          {!node.fill && (
            <option value="existing" disabled={excluded || !candidates.length}>
              {t('workshop.apply.existing')}
            </option>
          )}
          {occupant && (
            <option value="store">{t(node.fill ? 'workshop.editor.discard' : 'gearPages.statusActions.store')}</option>
          )}
        </select>
      </div>
      {rivals.map(rival => (
        <div key={rival.id} className="flex flex-wrap items-center gap-x-3 gap-y-1 text-amber-800 dark:text-amber-200">
          <p>{t('workshop.apply.rival', { name: rival.label })}</p>
          <button type="button" className={linkButtonClass} onClick={() => onGo(rival)}>
            {t('workshop.apply.goTo', { name: rival.label })}
          </button>
          {!rival.occupant && (
            <button
              type="button"
              data-edits
              className={linkButtonClass}
              onClick={() => change({ ...picks, [rival.id]: switchMode(rival.pick, rival.mode, 'skip') })}
            >
              {t('workshop.apply.leaveOut', { name: rival.label })}
            </button>
          )}
        </div>
      ))}
      {!active && descendants.length > 0 && (
        <button
          type="button"
          data-edits
          className={linkButtonClass}
          onClick={() => change(Object.fromEntries(Object.entries(picks).filter(([key]) => !key.startsWith(id + '/'))))}
        >
          {t('workshop.apply.clear')}
        </button>
      )}
      {mode === 'existing' && (
        <SelectField
          label={t('workshop.apply.part')}
          value={pick.id ?? ''}
          onChange={chosen => change({ ...picks, [id]: { mode, id: chosen, store: pick.store, kept: pick.kept } })}
        >
          <option disabled value="">
            {t('workshop.editor.choose')}
          </option>
          {candidates.map(r => (
            <option key={r.target.id} value={r.target.id}>
              {rowTitle(r)}
            </option>
          ))}
        </SelectField>
      )}
      {node.bike?.sides && (
        <BikeSide
          sides={node.bike.sides}
          value={node.bike.bikePosition}
          onChange={bikePosition => update({ bikePosition })}
        />
      )}
      {occupant && active && mode !== 'keep' && !node.bike && (
        <Choice checked={!!pick.store} onChange={store => update({ store })}>
          {t(node.fill ? 'workshop.apply.consume' : 'workshop.apply.store', { name: item })}
        </Choice>
      )}
      {active && <Required node={node} update={update} />}
      {active && <SlotDetails node={node} schema={schema} update={update} />}
      {parts.nodes.length > 0 && (
        <Section
          title={t('workshop.apply.children')}
          summary={
            parts.nodes
              .filter(part => part.mode !== 'skip' && part.mode !== 'store')
              .map(part => part.title)
              .join(', ') || t('workshop.apply.childrenNone')
          }
          open={trouble}
        >
          {parts.content}
        </Section>
      )}
    </div>
  )
}

function Form({
  schema,
  template,
  root,
  props,
}: {
  schema: EffectiveGearSchema
  template: Template
  root?: WorkshopRow
  props: ApplyTemplateProps
}) {
  const { t, language, label } = useLabels()
  const [picks, setPicks] = useState<Picks>({})
  const [type, setType] = useState(template.gearType ?? template.componentType)
  const [accepted, setAccepted] = useState(false)
  const changed = props.template?.key === template.key && !deepEqual(props.template, template)
  const [attempted, setAttempted] = useState(false)
  const { at, zone, inventory, operations, PartIcon } = props
  const application = {
    fresh: props.fresh && !!root && root.target.id === props.target?.target.id,
    schema,
    template,
    target: root,
    inventory,
    operations,
    at,
    zone,
    language,
    rootType: type,
  }
  const plan = planApplication(application, picks)
  const types = template.gearType ? schema.gearTypes : (schema.componentTypes ?? [])
  const rootScope = schema.gearTypes.find(g => g.key === template.gearType)?.scope
  const options = offered<GearType | ComponentType>(types, type).filter(
    c =>
      path(types, c.key).includes(template.gearType ?? template.componentType ?? '') &&
      (!('scope' in c) || (c.scope === rootScope && holdsParts(c.defaultAssignmentRoleKey))),
  )
  const [owner, ...positions] = plan.nodes
  // A place that a chosen assembly offers is not listed a second time.
  const slots = positions.filter(node => !node.within)
  const prefix = useId()
  const goTo = (node: Node) => {
    const select = document.getElementById(prefix + node.id)
    if (!select) return
    revealField(select)
    select.scrollIntoView?.({ block: 'center' })
  }
  const nodeOf = (id: string) => slots.filter(node => node.id === id)
  const rivalsOf = (node: Node) =>
    plan.problems.flatMap(problem =>
      problem.code === 'occupied' && problem.nodes.includes(node.id)
        ? problem.nodes.filter(id => id !== node.id).flatMap(nodeOf)
        : [],
    )
  // Empty positions that can simply be created; alternatives and fillings need a choice. A position whose
  // setting is still open, like the shock before the frame design is known, may not exist at all.
  const openIn = (nodes: Node[]) =>
    nodes.filter(s => !s.additional && staysEmpty(s) && !s.awaitsSetting && !s.slot?.alternative && !s.fill)
  const open = openIn(positions)
  const taken = (nodes: Node[]): Picks => Object.fromEntries(nodes.map(s => [s.id, { ...s.pick, mode: 'new' }]))
  function takeAll() {
    // The assemblies first: what fits inside them goes there and not next to them.
    const assembled = { ...picks, ...taken(open.filter(s => s.slot?.projects)) }
    setPicks({ ...assembled, ...taken(openIn(planApplication(application, assembled).nodes)) })
  }
  const problemsInside = (node: Node) =>
    plan.problems.some(
      problem => (attempted || problem.code === 'occupied') && problem.nodes.some(id => id.startsWith(node.id + '/')),
    )
  function renderSlots(parent: Node): ReactNode {
    return slots
      .filter(node => node.parent === parent)
      .map(node => (
        <SlotEditor
          key={node.id}
          node={node}
          PartIcon={PartIcon}
          schema={schema}
          picks={picks}
          change={setPicks}
          inventory={inventory}
          rivals={rivalsOf(node)}
          selectId={prefix + node.id}
          onGo={goTo}
          parts={{ nodes: slots.filter(part => part.parent === node), content: renderSlots(node) }}
          trouble={problemsInside(node)}
        />
      ))
  }
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (reportInvalidField(event.currentTarget)) return
    setAttempted(true)
    if (plan.errors.length || !plan.changes.length || (changed && !accepted) || props.pending || props.waiting) return
    props.onReview(plan.changes, root?.target)
  }
  return (
    <form noValidate className="min-w-0 space-y-4" onSubmit={submit}>
      {!root && options.length > 1 && (
        <SelectField
          label={t('gearPages.form.type')}
          value={type ?? ''}
          onChange={type => {
            setType(type)
            setPicks({})
          }}
        >
          {options.map(c => (
            <option key={c.key} value={c.key}>
              {label(c)}
            </option>
          ))}
        </SelectField>
      )}
      {changed && (
        <Choice checked={accepted} onChange={setAccepted}>
          {t('workshop.apply.changed')}
        </Choice>
      )}
      {slots.length > 0 && <Summary nodes={plan.nodes} />}
      <Details node={owner} schema={schema} update={patch => setPicks({ ...picks, '': { ...picks[''], ...patch } })} />
      {slots.length > 0 && (
        <div className="space-y-2">
          <div className="flex flex-wrap items-baseline justify-between gap-2">
            <h3 className="text-base font-semibold">{t('workshop.catalog.positions')}</h3>
            {open.length > 0 && (
              <button type="button" data-edits className={linkButtonClass} onClick={takeAll}>
                {t('workshop.apply.takeAll', { count: open.length })}
              </button>
            )}
          </div>
          <p className={mutedClass}>{t('workshop.apply.positionsHelp')}</p>
          <div>{renderSlots(owner)}</div>
        </div>
      )}
      {props.renderTime()}
      {attempted && !!plan.errors.length && (
        <ul role="alert" className="space-y-1 text-rose-700 dark:text-rose-300">
          {plan.problems.map(problem => (
            <li key={problem.code + problem.nodes.join()}>
              {problem.nodes.flatMap(nodeOf).map(node => (
                <button
                  key={node.id}
                  type="button"
                  className="mr-2 cursor-pointer font-medium underline focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
                  onClick={() => goTo(node)}
                >
                  {node.label}
                </button>
              ))}
              {problem.code === 'chooseSide'
                ? t('workshop.bike.chooseSide', { defaultValue: 'Choose the mounting side.' })
                : t('workshop.apply.errors.' + problem.code)}
            </li>
          ))}
        </ul>
      )}
      <FormActions
        problem={
          props.waiting
            ? t('workshop.editor.errors.loading')
            : changed && !accepted
              ? t('workshop.apply.confirmChanged')
              : !plan.changes.length && !plan.errors.length
                ? t('workshop.apply.unchanged')
                : undefined
        }
        onClose={props.onCancel}
      />
    </form>
  )
}
function Panel(props: ApplyTemplateProps) {
  const { t, language } = useLabels()
  const { data, isFetching, isError, refetch } = useGearSchemaQuery()
  const schema = data?.schema
  const [key, setKey] = useState(props.template?.key ?? '')
  const [dest, setDest] = useState(props.target ? targetKey(props.target.target) : '')
  const template = schema?.templates?.find(v => v.key === key)
  const pool = [...props.equipment, ...props.inventory]
  if (props.target && !pool.some(r => targetKey(r.target) === targetKey(props.target!.target))) pool.push(props.target)
  const targets = schema && template ? pool.filter(row => applies(schema, template, row)) : []
  const target = targets.find(r => targetKey(r.target) === dest)
  const targetTitle = useRowTitles(targets)
  const ready = !!template && !!schema && (!!target || dest === 'new')
  return (
    <section className="min-w-0 space-y-3 text-sm wrap-anywhere">
      {isError ? (
        <LoadFailed onRetry={refetch} />
      ) : !schema ? (
        <Loading text={t('common.loading')} />
      ) : (
        <fieldset disabled={props.pending || isFetching} className="min-w-0 space-y-4">
          <div className={grid}>
            <SelectField
              label={t('workshop.apply.template')}
              value={template?.key ?? ''}
              onChange={selected => {
                setKey(selected)
                const next = schema.templates?.find(v => v.key === selected)
                if (target && next && !applies(schema, next, target)) setDest('')
              }}
            >
              <option disabled value="">
                {t('workshop.editor.choose')}
              </option>
              {offered(schema.templates, template?.key).map(v => (
                <option key={v.key} value={v.key}>
                  {title(v, language)}
                </option>
              ))}
            </SelectField>
            {template && (
              <SelectField
                label={t('workshop.apply.target')}
                value={target || dest === 'new' ? dest : ''}
                onChange={setDest}
              >
                <option disabled value="">
                  {t('workshop.editor.choose')}
                </option>
                <option value="new">
                  {t(template.gearType ? 'workshop.apply.createGear' : 'workshop.apply.createAssembly')}
                </option>
                {targets.map(r => (
                  <option key={targetKey(r.target)} value={targetKey(r.target)}>
                    {targetTitle(r)}
                  </option>
                ))}
              </SelectField>
            )}
          </div>
          {key && !template && <p role="alert">{t('workshop.apply.errors.missing')}</p>}
          {ready && (
            <Form
              key={JSON.stringify([key, dest, data.etag])}
              schema={schema}
              template={template}
              props={props}
              root={target}
            />
          )}
        </fieldset>
      )}
      {(!ready || isError) && (
        <div className="flex justify-end">
          <button type="button" onClick={props.onCancel} className={secondaryClass}>
            {t('gearPages.actions.cancel')}
          </button>
        </div>
      )}
    </section>
  )
}
export function ApplyTemplate(props: ApplyTemplateProps) {
  const session = useAuthSessionRevision()
  return <Panel key={session} {...props} />
}
