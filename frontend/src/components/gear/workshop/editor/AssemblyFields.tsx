import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { gearSchemaLabel, optionSetOptions } from '@/lib/gearSchemaHelpers'
import { NumberField } from '../NumberField'
import { defaultsFor, path } from './catalog'
import type { WorkshopRow } from '@/api/workshop'
import { Choice, grid, rowTitle, SelectField, type FieldsProps, VolumeField } from './fields'
import { fieldClass, inputClass, mutedClass } from '../controls'
import { childChoice, type FillDraft, renewedAmount } from './plan'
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

export function AssemblyFields({
  schema,
  draft,
  plan,
  update,
  equipment,
  zone,
}: FieldsProps & { equipment: readonly WorkshopRow[]; zone?: string }) {
  const { t, i18n } = useTranslation()
  const label = usePartActionLabel()
  const language = supportedLanguageFrom(i18n.language)
  const work = plan.intent === 'work'
  const swap = plan.intent === 'swap'
  const set = plan.source && defaultsFor(schema, plan.source).behavior === 'set'
  const writeFill = (id: string, next: FillDraft) => update({ fills: { ...draft.fills, [id]: next } })
  // The fill the change is about: topped up, replaced by a new one, or gone with the new setup.
  const filled = work || swap ? plan.sourceFill && plan.source?.fill : undefined
  const fillChange = !plan.fill || plan.discardOnly ? 'discard' : work ? 'refill' : 'renew'
  const onAssembly = [...plan.children, ...plan.companions.map(item => item.row), ...plan.projected]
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
      {Object.keys(plan.setup).length > 0 && (
        <div data-error="setup">
          <Choice checked={draft.setupConfirmed} onChange={setupConfirmed => update({ setupConfirmed })}>
            {t('workshop.editor.setup', {
              name: plan.parent?.name,
              values: Object.entries(plan.setup)
                .map(([key, v]) => {
                  const attribute = schema.attributes.find(a => a.key === key)
                  const option = optionSetOptions(schema, attribute?.optionSetKey).find(o => o.key === v)
                  return option ? gearSchemaLabel(option, language) : v
                })
                .join(', '),
            })}
          </Choice>
        </div>
      )}
      {(swap ||
        plan.intent === 'retire' ||
        plan.intent === 'store' ||
        plan.intent === 'transfer' ||
        plan.intent === 'create') &&
        onAssembly.length > 0 && (
          <fieldset className="min-w-0 space-y-2">
            <legend className="font-medium">{t('workshop.editor.children')}</legend>
            {onAssembly.map(row => {
              const id = row.target.id
              const isFill = defaultsFor(schema, row).behavior === 'fill'
              const projected = plan.projected.includes(row)
              const companion = plan.companions.some(item => item.row === row)
              const keeper = companion ? plan.source : plan.existing
              if (isFill)
                return (
                  <p key={id} className={mutedClass}>
                    {t(
                      plan.affected.some(item => item.row === row)
                        ? 'workshop.editor.fillStays'
                        : 'workshop.editor.fillStaysMounted',
                      { name: rowTitle(row) },
                    )}
                  </p>
                )
              return (
                <SelectField
                  label={rowTitle(row)}
                  key={id}
                  value={childChoice(draft, plan.companions, row)}
                  onChange={choice =>
                    update({ children: { ...draft.children, [id]: choice as 'stay' | 'take' | 'store' } })
                  }
                >
                  <option value="stay">{t('workshop.editor.stay')}</option>
                  {(projected || companion || swap) && (
                    <option value="take">
                      {t('workshop.editor.take', {
                        name: keeper?.name || draft.identity.name || t('workshop.editor.replacement'),
                      })}
                    </option>
                  )}
                  {!projected && !companion && <option value="store">{t('gearPages.statusActions.store')}</option>}
                </SelectField>
              )
            })}
          </fieldset>
        )}
      {plan.affected.map(({ row, canClose }) => {
        const id = row.target.id
        const value = draft.fills[id] ?? {}
        const purchases = equipment.filter(
          p =>
            p.at.state !== 'retired' &&
            path(schema.gearTypes, p.typeKey).includes(defaultsFor(schema, row).sourceGearType ?? ''),
        )
        return (
          <div key={id} data-error="fillChoice" className="space-y-2">
            <SelectField
              label={rowTitle(row)}
              value={value.choice ?? ''}
              onChange={choice => {
                // A renewed fill starts with the amount the old one started with, until the user changes it.
                const amount = choice === 'renew' && !value.volume ? renewedAmount(row) : {}
                writeFill(id, { ...value, ...amount, choice: choice as FillDraft['choice'], closed: false })
              }}
            >
              <option value="" disabled>
                {t('workshop.editor.choose')}
              </option>
              {canClose && <option value="keep">{t('workshop.editor.keep')}</option>}
              {canClose && <option value="renew">{t('workshop.parts.actions.renew')}</option>}
              <option value="discard">{t('workshop.editor.discard')}</option>
            </SelectField>
            {value.choice === 'keep' && <Closed value={value} onChange={next => writeFill(id, next)} />}
            {value.choice === 'renew' && (
              <Volume value={value} onChange={next => writeFill(id, next)} purchases={purchases} zone={zone} closure />
            )}
            {(value.choice === 'renew' || value.choice === 'discard') && (
              <FillChange fill={row.fill} change={value.choice} draft={value} />
            )}
          </div>
        )
      })}
    </>
  )
}
