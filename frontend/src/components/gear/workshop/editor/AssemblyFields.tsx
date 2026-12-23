import { useTranslation } from 'react-i18next'
import { NumberField } from '../NumberField'
import { defaultsFor } from './catalog'
import type { WorkshopRow } from '@/api/workshop'
import { Choice, grid, rowTitle, SelectField, type FieldsProps, VolumeField } from './fields'
import { fieldClass, inputClass, mutedClass } from '../controls'
import { type FillDraft } from './plan'
import { FillChange } from './FillChange'
import { purchaseAge } from '../partAge'
import { usePartActionLabel } from '../usePartActionLabel'

function Volume({
  value,
  onChange,
  purchases,
  closure,
  zone,
}: {
  value: FillDraft
  onChange: (next: FillDraft) => void
  purchases: WorkshopRow[]
  closure: boolean
  zone?: string
}) {
  const { t } = useTranslation()
  return (
    <div className="space-y-2" data-error="volume">
      <VolumeField value={value} onChange={change => onChange({ ...value, ...change })} required />
      {purchases.length > 0 && (
        <SelectField
          label={t('workshop.editor.bottle')}
          value={value.purchaseGearId ?? ''}
          onChange={purchaseGearId => onChange({ ...value, purchaseGearId })}
        >
          <option value="">{t('workshop.editor.noBottle')}</option>
          {purchases.map(row => (
            <option key={row.target.id} value={row.target.id}>
              {[rowTitle(row), purchaseAge(row.age, zone ?? 'UTC', t)].filter(Boolean).join(' · ')}
            </option>
          ))}
        </SelectField>
      )}
      {closure && <Closed value={value} onChange={onChange} />}
    </div>
  )
}

function Closed({ value, onChange }: { value: FillDraft; onChange: (next: FillDraft) => void }) {
  const { t } = useTranslation()
  return (
    <div data-error="closure">
      <Choice checked={!!value.closed} onChange={closed => onChange({ ...value, closed })}>
        {t('workshop.editor.closed')}
      </Choice>
    </div>
  )
}

export function AssemblyFields({ schema, draft, plan, update, zone }: FieldsProps & { zone?: string }) {
  const { t } = useTranslation()
  const label = usePartActionLabel()
  const work = plan.intent === 'work'
  const swap = plan.intent === 'swap'
  const set = plan.source && defaultsFor(schema, plan.source).behavior === 'set'
  const writeFill = (id: string, next: FillDraft) => update({ fills: { ...draft.fills, [id]: next } })
  // The fill the change is about: topped up, replaced by a new one, or gone with the new setup.
  const filled = work || swap ? plan.sourceFill && plan.source?.fill : undefined
  const fillChange = !plan.fill || plan.discardOnly ? 'discard' : work ? 'refill' : 'renew'
  return (
    <>
      {plan.fill && (plan.isNew || work) && (
        <fieldset className="min-w-0">
          <legend className="mb-1 font-medium">
            {work ? label('work', plan.source) : t('workshop.editor.initialFill')}
          </legend>
          <Volume
            value={draft.fills.main ?? {}}
            onChange={next => writeFill('main', next)}
            purchases={plan.purchases}
            closure={plan.needsClosure}
            zone={zone}
          />
        </fieldset>
      )}
      {filled && !plan.existing && <FillChange fill={filled} change={fillChange} draft={draft.fills.main} />}
      {work && set && (
        <fieldset className="min-w-0 space-y-3">
          <legend className="font-medium">{label('work', plan.source)}</legend>
          <div data-error="count replaceSet">
            <label className={fieldClass}>
              {t('workshop.editor.count')}
              <NumberField
                className={inputClass}
                whole
                min={1}
                required
                value={draft.count}
                onChange={count => update({ count })}
              />
            </label>
            {plan.setSize !== undefined && (
              <p className={mutedClass}>{t('workshop.editor.setSize', { size: plan.setSize })}</p>
            )}
          </div>
          {plan.setSize === undefined && (
            <div data-error="unknownSize">
              <Choice checked={draft.unknownSize} onChange={unknownSize => update({ unknownSize })}>
                {t('workshop.editor.partialUnknown')}
              </Choice>
            </div>
          )}
          <div className={grid}>
            <label className={fieldClass}>
              {t('workshop.editor.side')}
              <input className={inputClass} value={draft.side} onChange={e => update({ side: e.target.value })} />
            </label>
            <label className={fieldClass}>
              {t('workshop.editor.slot')}
              <input
                className={inputClass}
                value={draft.position}
                onChange={e => update({ position: e.target.value })}
              />
            </label>
          </div>
        </fieldset>
      )}
    </>
  )
}
