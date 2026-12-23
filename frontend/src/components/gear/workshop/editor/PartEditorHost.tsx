import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { usePartDefaults } from '../apply/usePartDefaults'
import { PartCostFields, useCostInputs } from '../costs/CostAttachments'
import { stockPayer } from '../costs/ledgerCommands'
import type { CostChange } from '../costs/types'
import { PartEditor, type PartEditorContext, type PartEditorProps } from '../PartEditor'

export interface PartEditorHostProps extends Omit<PartEditorProps, 'renderExtras' | 'onReview'> {
  zone: string
  /** The context names the part the change keeps working on, e.g. the replacement of a swap. */
  onReview: PartEditorProps['onReview']
}

/** Work on a part and new parts can carry a cost; changes of the part itself cannot. */
function costable(context: PartEditorContext) {
  return context.intent === 'work' || context.isNew
}

/**
 * The part editor with what a page adds to it: defaults of the part type
 * (intervals, fields, completed tasks) and an optional cost of the work or
 * the new part, all confirmed in one request.
 */
export function PartEditorHost({ zone, onReview, ...props }: PartEditorHostProps) {
  const { t } = useTranslation()
  const { applyDefaults, renderExtras } = usePartDefaults({
    equipment: props.equipment,
    inventory: props.inventory,
    zone,
  })
  const [cost, setCost] = useState<CostChange[] | null>([])
  const [incomplete, setIncomplete] = useState(false)
  return (
    <PartEditor
      {...props}
      zone={zone}
      renderExtras={context => (
        <>
          {renderExtras(context)}
          {costable(context) && (
            <PartCost
              key={[context.intent, context.target.id ?? context.target.localRef].join('/')}
              context={context}
              gearId={props.gearId}
              equipment={props.equipment}
              onChange={changes => {
                setCost(changes)
                if (changes) setIncomplete(false)
              }}
            />
          )}
          {incomplete && (
            <p role="alert" className="text-sm text-rose-700 dark:text-rose-300">
              {t('workshop.care.problems.costs')}
            </p>
          )}
        </>
      )}
      onReview={(changes, context, refused) => {
        const defaults = applyDefaults(changes, context)
        if (!defaults) return
        const extra = costable(context) ? cost : []
        if (extra === null) {
          setIncomplete(true)
          return
        }
        onReview(extra.length ? [...defaults, ...extra] : defaults, context, refused)
      }}
    />
  )
}

function PartCost({
  context,
  gearId,
  equipment,
  onChange,
}: {
  context: PartEditorContext
  gearId?: string
  equipment: PartEditorProps['equipment']
  onChange: (changes: CostChange[] | null) => void
}) {
  const inputs = useCostInputs(gearId)
  return (
    <PartCostFields
      context={{ target: context.target, at: context.at, setChanges: onChange }}
      rows={equipment}
      {...inputs}
      defaultPayer={partPayer(context, gearId)}
    />
  )
}

/**
 * The equipment the part goes to or sits on pays by default; a new part without equipment is a stock addition,
 * paid from the stock.
 */
export function partPayer(context: Pick<PartEditorContext, 'parent' | 'source' | 'isNew'>, gearId?: string) {
  const place = context.parent ?? context.source
  const equipment = place?.target.kind === 'gear' ? place.target.id : place?.at.gearId
  if (equipment) return equipment
  return context.isNew ? stockPayer : (gearId ?? '')
}
