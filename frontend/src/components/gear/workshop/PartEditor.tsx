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
import { initialDraft, planPart, type Draft, type EditorInput, type PartEditorContext } from './editor/plan'
import { OccupiedPositions, type SwapOther } from './editor/PositionFields'
import { nameOf } from './rows'
import { usePartActionLabel } from './usePartActionLabel'
import { CopyChoices, Replacement } from './editor/Replacement'

export type { PartEditorContext, PartEditorIntent } from './editor/plan'
export interface PartEditorProps extends EditorInput {
  renderTime: () => ReactNode
  onReview: (changes: WorkshopChange[], context: PartEditorContext) => void
  onCancel: () => void
  /** The form went from replacing a fill or set to working on it, or back. */
  onMode?: (intent: 'swap' | 'work') => void
  /** Saves a personal part type or remembered field names from inside the editor. */
  onCatalog?: CatalogChange
  /** Goes on with the swap of the part that holds the position in question. */
  onSwap?: SwapOther
  pending?: boolean
  /** The workshop zone; it decides the day ages are counted to. */
  zone?: string
}

/** Problems that another field settles than the one they are named after. */
const fieldOf: Partial<Record<string, string>> = { misfit: 'type' }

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
  const { row, inventory, equipment, onCancel, pending } = props
  const [intent, setIntent] = useState(props.intent)
  const previous = useRef<Draft | undefined>(undefined)
  const [draft, setDraft] = useState(() => initialDraft(schema, props))
  const [attempted, setAttempted] = useState(false)
  const form = useRef<HTMLFormElement>(null)

  const plan = planPart(schema, { ...props, intent }, draft, units)
  const { problem, source } = plan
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
    props.onReview(plan.changes, context)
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
        occupantOf={plan.occupantOf}
        slotKey={plan.slotKey}
        stock={registering && !plan.fill}
        currentSlot={source?.at.slot}
        onParent={(parent, slot) => update({ parent, slot, children: {} })}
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
    </>
  )
  // A new part shows the time only once it goes somewhere.
  const timed = !registering || !!draft.parent || problem === 'time' || Object.keys(draft.balances).length > 0
  const time = <div data-error="time unavailable">{props.renderTime()}</div>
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
        {swapping && <Replacement {...fields} inventory={inventory} equipment={equipment} onSwap={props.onSwap} />}
        {!registering && time}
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
        <AssemblyFields {...fields} equipment={equipment} zone={props.zone} />
        {(editing || plan.isNew) && !plan.fill && <Balances {...fields} units={units} zone={props.zone} />}
        {!editing && !registering && (
          <label className={fieldClass}>
            <span>{t(working ? 'gearPages.form.notes' : 'workshop.editor.reason')}</span>
            <input className={inputClass} value={draft.note} onChange={e => update({ note: e.target.value })} />
          </label>
        )}
        {problem && problem !== 'occupied' && (attempted || problem === 'replaceSet' || problem === 'history') && (
          <p role="alert" tabIndex={-1} data-error={problem} className="text-sm text-rose-700 dark:text-rose-300">
            {t('workshop.editor.errors.' + problem, {
              name: source && nameOf(source),
              other:
                (problem === 'exchange' ? plan.existing : plan.departure?.occupant)?.name ||
                t('workshop.editor.replacement'),
            })}
          </p>
        )}
        {problem === 'history' && editing && row?.identity && (
          <button type="button" className={secondaryClass} onClick={() => setDraft(initialDraft(schema, props))}>
            {t('workshop.editor.refresh')}
          </button>
        )}
        <FormActions
          problem={undefined}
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
