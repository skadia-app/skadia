import { useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { ArrowRight } from 'lucide-react'
import type { WorkshopChange } from '@/api/workshop'
import { useAuthSessionRevision } from '@/lib/authSession'
import { useGearSchema } from '@/lib/gearSchema'
import { useUser } from '@/providers/UserProvider'
import { AssemblyFields } from './editor/AssemblyFields'
import { Balances } from './editor/Balances'
import { defaultsFor, parentKey } from './editor/catalog'
import { Destination } from './editor/Destination'
import { rowTitle } from './editor/fields'
import { fieldClass, FormActions, inputClass, mutedClass, secondaryClass } from './controls'
import { reportInvalidField, revealField } from '../formValidity'
import { IdentityFields } from './editor/IdentityFields'
import type { CatalogChange } from './editor/OwnType'
import { initialDraft, planPart, type Draft, type EditorInput, type PartEditorContext, type Plan } from './editor/plan'
import { OccupiedPositions, type SwapOther } from './editor/PositionFields'
import { ContradictedEntry } from './ContradictedEntry'
import { refusalMessages, type Refusal } from './refusal'
import { lookup, nameOf } from './rows'
import { usePartActionLabel } from './usePartActionLabel'
import { CopyChoices, CopyIntervals, Replacement } from './editor/Replacement'
import { RemoteFunctionField } from './editor/remoteFunctions'

export type { PartEditorContext, PartEditorIntent } from './editor/plan'
export interface PartEditorProps extends EditorInput {
  renderTime: () => ReactNode
  /** Hands the change over for confirmation; `refused` brings back why it cannot be recorded like this. */
  onReview: (changes: WorkshopChange[], context: PartEditorContext, refused: (refusal: Refusal) => void) => void
  onCancel: () => void
  /** The form went from replacing a fill or set to working on it, or back. */
  onMode?: (intent: 'swap' | 'work') => void
  renderExtras?: (context: PartEditorContext) => ReactNode
  /** Saves a personal part type or remembered field names from inside the editor. */
  onCatalog?: CatalogChange
  /** Goes on with the swap of the part that holds the position in question. */
  onSwap?: SwapOther
  pending?: boolean
  /** What was recorded at the chosen time is still being read; the form stays open for further entries. */
  waiting?: boolean
  /** The workshop zone; it decides the day ages are counted to. */
  zone?: string
}

/** Problems that another field settles than the one they are named after. */
const fieldOf: Partial<Record<string, string>> = { misfit: 'type' }

/** Why the server refused the change, next to the field that settles it. */
function Refused({ messages, children }: { messages?: readonly string[]; children?: ReactNode }) {
  if (!messages?.length) return null
  return (
    <div role="alert" tabIndex={-1} data-refused className="space-y-1 text-sm text-rose-700 dark:text-rose-300">
      {messages.map(message => (
        <p key={message}>{message}</p>
      ))}
      {children}
    </div>
  )
}

function EditorProblem({ plan }: { plan: Plan }) {
  const { t } = useTranslation()
  const { problem, source } = plan
  if (!problem) return null
  const sideMissing =
    (problem === 'slot' && plan.bike && !plan.bike.bikePosition) ||
    (problem === 'departure' && plan.departure?.bike && !plan.departure.bike.bikePosition)
  return (
    <p role="alert" tabIndex={-1} data-error={problem} className="text-sm text-rose-700 dark:text-rose-300">
      {sideMissing
        ? t('workshop.bike.chooseSide', { defaultValue: 'Choose the mounting side.' })
        : t('workshop.editor.errors.' + problem, {
            name: source && nameOf(source),
            other:
              (problem === 'exchange' ? plan.existing : plan.departure?.occupant)?.name ||
              t('workshop.editor.replacement'),
          })}
    </p>
  )
}

/** The owner keeps this form mounted while reviewing the atomic request. */
export function PartEditor(props: PartEditorProps) {
  const revision = useAuthSessionRevision()
  return (
    <EditorForm key={[revision, props.intent, props.row?.target.kind, props.row?.target.id].join('/')} {...props} />
  )
}
function EditorForm(props: PartEditorProps) {
  const { t } = useTranslation()
  const schema = useGearSchema()
  const actionLabel = usePartActionLabel()
  const { units } = useUser()
  const { row, inventory, equipment, onCancel, renderExtras, pending } = props
  const [intent, setIntent] = useState(props.intent)
  const previous = useRef<Draft | undefined>(undefined)
  const [draft, setDraft] = useState(() => initialDraft(schema, props))
  const [attempted, setAttempted] = useState(false)
  // A refusal counts for the entries it was given for; it disappears with the next change of them.
  const [refused, setRefused] = useState<{ refusal: Refusal; draft: Draft; pastAt?: string }>()
  const stands = refused?.draft === draft && refused.pastAt === props.pastAt
  const refusal = stands ? refusalMessages(refused.refusal, t) : {}
  const contradicted = stands && 'problem' in refused.refusal && (
    <ContradictedEntry
      problem={refused.refusal.problem}
      zone={props.zone}
      targetLabel={target => {
        const known = lookup([...equipment, ...inventory], target)
        return known && nameOf(known)
      }}
    />
  )
  const form = useRef<HTMLFormElement>(null)

  const plan = planPart(schema, { ...props, intent }, draft, units)
  const { problem, source, remoteFunctions } = plan
  const update = (patch: Partial<Draft>) => setDraft(prev => ({ ...prev, ...patch }))
  const fields = { schema, plan, draft, update }
  const sourceType = source && defaultsFor(schema, source)
  const assembly = source?.at.parentId && (sourceType?.behavior === 'fill' || sourceType?.behavior === 'set')
  const swapping = intent === 'swap'
  const registering = intent === 'create'
  const editing = intent === 'edit'
  const moving = intent === 'transfer'
  const working = intent === 'work'
  const changeMode = (next: 'swap' | 'work') => {
    setIntent(next)
    props.onMode?.(next)
    const restored = previous.current
    previous.current = draft
    setDraft(restored ?? initialDraft(schema, { ...props, intent: next }))
    setAttempted(false)
  }
  const { context } = plan
  function review() {
    if (props.waiting) return
    if (reportInvalidField(form.current)) return
    if (problem) {
      setAttempted(true)
      const at = fieldOf[problem] ?? problem
      const field = form.current?.querySelector<HTMLElement>(
        '[data-error~="' + at + '"] input, [data-error~="' + at + '"] select',
      )
      if (field) revealField(field)
      else
        requestAnimationFrame(() =>
          form.current?.querySelector<HTMLElement>('[role="alert"][data-error="' + problem + '"]')?.focus(),
        )
      return
    }
    props.onReview(plan.changes, context, refusal => {
      setRefused({ refusal, draft, pastAt: props.pastAt })
      requestAnimationFrame(() => {
        const message = form.current?.querySelector<HTMLElement>('[data-refused]')
        if (message) revealField(message)
      })
    })
  }
  const rows = [...equipment, ...inventory]
  const destination = (
    <>
      <Destination
        schema={schema}
        parents={plan.parents}
        rows={rows}
        typeKey={plan.typeKey}
        selected={draft.parent}
        positions={plan.positions}
        bike={plan.bike}
        onBikePosition={bikePosition => update({ bikePosition })}
        occupantOf={plan.occupantOf}
        slotKey={plan.slotKey}
        stock={registering && !plan.fill}
        currentSlot={source?.at.slot}
        onParent={(parent, slot) => update({ parent, slot, bikePosition: undefined, children: {} })}
        onSlot={slot => update({ slot, children: {} })}
        onPlace={(parent, slot) => update({ parent, slot, children: {} })}
      />
      {plan.occupied && (
        <OccupiedPositions
          schema={schema}
          holder={plan.parent}
          positions={plan.occupied}
          part={source}
          rows={rows}
          onSwap={props.onSwap}
        />
      )}
      <Refused messages={refusal.place} />
    </>
  )
  // A new part shows the time only once it goes somewhere, and not every change has a place to choose.
  const timed = !registering || !!draft.parent || problem === 'time' || Object.keys(draft.balances).length > 0
  const elsewhere = [
    refusal.other,
    !timed && refusal.time,
    !(moving || swapping || registering) && refusal.place,
  ].flatMap(messages => messages || [])
  const time = (
    <div data-error="time unavailable" className="space-y-2">
      {props.renderTime()}
      <Refused messages={refusal.time}>{contradicted}</Refused>
    </div>
  )
  return (
    <form
      ref={form}
      noValidate
      onSubmit={e => {
        e.preventDefault()
        review()
      }}
      className="min-w-0 text-sm wrap-anywhere"
    >
      <fieldset disabled={pending} className="min-w-0 space-y-4">
        {source && (
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <p className="font-semibold">{rowTitle(source)}</p>
              {parentKey(source) && (
                <p className={mutedClass}>
                  {[
                    source.at.gearId && equipment.find(p => p.target.id === source.at.gearId)?.name,
                    source.at.parentId && inventory.find(p => p.target.id === source.at.parentId)?.name,
                  ]
                    .filter(Boolean)
                    .join(' · ')}
                </p>
              )}
            </div>
            {assembly && (swapping || working) && (
              <button type="button" className={secondaryClass} onClick={() => changeMode(swapping ? 'work' : 'swap')}>
                {swapping
                  ? actionLabel('work', source)
                  : t(plan.sourceFill ? 'workshop.editor.renewOrSwitch' : 'workshop.editor.replaceSet')}
              </button>
            )}
          </div>
        )}
        {moving && destination}
        {swapping && (
          <>
            <Replacement {...fields} inventory={inventory} equipment={equipment} onSwap={props.onSwap} />
            <Refused messages={refusal.place} />
          </>
        )}
        {!registering && time}
        {remoteFunctions && (
          <RemoteFunctionField
            schema={schema}
            value={remoteFunctions.values}
            disabled={props.waiting || problem === 'history'}
            onChange={values => update({ mountingRemoteFunctions: { origin: remoteFunctions.origin, values } })}
          />
        )}
        {(editing || plan.isNew) && (
          <IdentityFields {...fields} onCatalog={props.onCatalog}>
            {/* What the part is decides where it fits, so its type comes before the place. */}
            {registering && (
              <>
                {destination}
                {timed && time}
              </>
            )}
          </IdentityFields>
        )}
        {swapping && !plan.discardOnly && <CopyChoices {...fields} />}
        <Refused messages={refusal.identity} />
        <AssemblyFields {...fields} equipment={equipment} zone={props.zone} />
        <Refused messages={refusal.work} />
        {(editing || plan.isNew) && !plan.fill && <Balances {...fields} units={units} zone={props.zone} />}
        {!editing && !registering && (
          <label className={fieldClass}>
            <span>{t(working ? 'gearPages.form.notes' : 'workshop.editor.reason')}</span>
            <input className={inputClass} value={draft.note} onChange={e => update({ note: e.target.value })} />
          </label>
        )}
        {/* The maintenance choices of a swap stay together: the old part's intervals, then the rules on offer. */}
        {swapping && !plan.discardOnly && renderExtras && <CopyIntervals {...fields} />}
        {renderExtras?.(context)}
        {problem && problem !== 'occupied' && (attempted || problem === 'replaceSet' || problem === 'history') && (
          <EditorProblem plan={plan} />
        )}
        {problem === 'history' && editing && row?.identity && (
          <button type="button" className={secondaryClass} onClick={() => setDraft(initialDraft(schema, props))}>
            {t('workshop.editor.refresh')}
          </button>
        )}
        <Refused messages={elsewhere}>{!timed && contradicted}</Refused>
        <FormActions
          problem={props.waiting ? t('workshop.editor.errors.loading') : undefined}
          label={
            <>
              {t('workshop.editor.review')}
              <ArrowRight className="size-4" aria-hidden />
            </>
          }
          onClose={onCancel}
        />
      </fieldset>
    </form>
  )
}
