import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import Collapsible from '@/components/geodata/Collapsible'
import { gearSchemaLabel, optionSetOptions } from '@/lib/gearSchemaHelpers'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import type { Attribute } from '@/lib/generatedGearSchema'
import { fieldValueText } from '../partFields'
import { acceptsReplacement, parentKey, removalDisposition } from './catalog'
import type { WorkshopRow } from '@/api/workshop'
import { Destination } from './Destination'
import { BikeSide, OccupiedPositions, PositionSelect, type SwapOther } from './PositionFields'
import { Choice, placedTitle, Section, SelectField, type FieldsProps } from './fields'

export function Replacement({
  schema,
  plan,
  draft,
  update,
  inventory,
  equipment,
  onSwap,
}: FieldsProps & { inventory: readonly WorkshopRow[]; equipment: readonly WorkshopRow[]; onSwap?: SwapOther }) {
  const { t } = useTranslation()
  const rows = [...equipment, ...inventory]
  const stock = t('workshop.editor.stock')
  const others = inventory.filter(p => acceptsReplacement(schema, plan.srcParent, plan.source, p))
  const free = others.filter(p => p.at.free)
  const swappable = others.filter(p => !p.at.free)
  const selected = others.find(r => r.target.id === draft.replacement)
  const selectedMounted = !!selected && !selected.at.free
  // Without a choice of its own the group follows the selection, so a chosen position exchange stays visible.
  const [opened, setOpened] = useState<boolean>()
  function choose(replacement: string) {
    const next = others.find(r => r.target.id === replacement)
    update({
      replacement,
      copy: [],
      copyIntervals: undefined,
      children: {},
      disposition: next && parentKey(next) ? 'exchange' : removalDisposition(schema, plan.source),
      slot: '',
      swapSlot: '',
      bikePosition: undefined,
      departurePosition: undefined,
      setupConfirmed: false,
    })
  }
  return (
    <>
      <div className="space-y-2" data-error="replacement">
        <SelectField label={t('workshop.editor.replacement')} value={draft.replacement} onChange={choose}>
          <option value="">{t('workshop.editor.create')}</option>
          {plan.sourceFill && <option value="discard">{t('workshop.editor.discard')}</option>}
          {free.length > 0 && (
            <optgroup label={stock}>
              {free.map(p => (
                <option key={p.target.id} value={p.target.id}>
                  {placedTitle(p, rows, stock)}
                </option>
              ))}
            </optgroup>
          )}
          {/* At another time the chosen part may be elsewhere; it stays visible until another one is chosen. */}
          {draft.replacement && draft.replacement !== 'discard' && !selected && (
            <option value={draft.replacement} disabled>
              {plan.existing ? placedTitle(plan.existing, rows, stock) : t('workshop.editor.choose')}
            </option>
          )}
          {selected && selectedMounted && (
            <optgroup label={t('workshop.editor.mountedSwap')}>
              <option value={selected.target.id}>{placedTitle(selected, rows, stock)}</option>
            </optgroup>
          )}
        </SelectField>
        {swappable.length > 0 && (
          <Collapsible
            title={t('workshop.editor.mountedSwapCount', { count: swappable.length })}
            open={opened ?? selectedMounted}
            onOpenChange={setOpened}
            contentClassName="px-3 pb-2"
          >
            <div role="radiogroup" aria-label={t('workshop.editor.mountedSwap')}>
              {swappable.map(p => (
                <label key={p.target.id} className="flex items-start gap-2 py-1 text-sm">
                  <input
                    type="radio"
                    name="replacement-exchange"
                    className="mt-0.5 size-4 shrink-0 accent-accent-DEFAULT"
                    checked={draft.replacement === p.target.id}
                    onChange={() => choose(p.target.id)}
                  />
                  {placedTitle(p, rows, stock)}
                </label>
              ))}
            </div>
          </Collapsible>
        )}
      </div>
      {(plan.bike || (plan.positions.length > 1 && plan.positions.some(position => !position.occupant))) && (
        <div data-error="slot occupied">
          <PositionSelect
            schema={schema}
            holder={plan.parent}
            positions={plan.positions}
            allowOccupied={!!plan.bike}
            value={plan.slotKey ?? ''}
            onChange={swapSlot => update({ swapSlot })}
          />
          {plan.bike?.sides && (
            <BikeSide
              sides={plan.bike.sides}
              value={plan.bike.bikePosition}
              onChange={bikePosition => update({ bikePosition })}
            />
          )}
        </div>
      )}
      {plan.occupied && (
        <OccupiedPositions
          schema={schema}
          holder={plan.parent}
          positions={plan.occupied}
          part={plan.source}
          rows={rows}
          onSwap={onSwap}
        />
      )}
      <DepartureFields schema={schema} plan={plan} draft={draft} update={update} rows={rows} />
    </>
  )
}

/** The old part either waits for review or leaves for the chosen destination. */
function DepartureFields({ schema, plan, draft, update, rows }: FieldsProps & { rows: readonly WorkshopRow[] }) {
  const { t } = useTranslation()
  const mounted = !!plan.existing && !!parentKey(plan.existing)
  return (
    <>
      {plan.previewOld && (
        <p>
          {t('workshop.bike.previewOld', { defaultValue: 'Choose what happens to the previous part during review.' })}
        </p>
      )}
      {!plan.sourceFill && !plan.previewOld && (
        <div data-error="exchange">
          <SelectField
            label={t('workshop.editor.departure', { name: plan.source?.name })}
            value={draft.disposition}
            onChange={disposition =>
              update({ disposition: disposition as typeof draft.disposition, slot: '', departurePosition: undefined })
            }
          >
            <option value="store">{t('gearPages.statusActions.store')}</option>
            <option value="retire">
              {t(
                removalDisposition(schema, plan.source) === 'retire'
                  ? 'workshop.editor.dispose'
                  : 'gearPages.statusActions.retire',
              )}
            </option>
            <option value="transfer">{t('gearPages.components.transfer')}</option>
            {mounted && <option value="exchange">{t('workshop.editor.exchange')}</option>}
          </SelectField>
        </div>
      )}
      {plan.departure && draft.disposition === 'transfer' && (
        <Destination
          schema={schema}
          parents={plan.departure.destinations}
          rows={rows}
          typeKey={plan.source?.typeKey}
          selected={draft.parent}
          positions={plan.departure.positions}
          bike={plan.departure.bike}
          onBikePosition={departurePosition => update({ departurePosition })}
          occupantOf={plan.departure.occupantOf}
          slotKey={plan.departure.slotKey}
          errors="departure departureOccupied"
          currentSlot={plan.source?.at.slot}
          onParent={(parent, slot) => update({ parent, slot, departurePosition: undefined })}
          onSlot={slot => update({ slot })}
        />
      )}
      {/* A mounted part without a position leaves none behind, so the old part gets one of its own there. */}
      {plan.departure && draft.disposition === 'exchange' && (plan.departure.bike || !plan.existing?.at.slot) && (
        <div data-error="departure departureOccupied">
          {plan.departure.positions.length > 0 && (
            <PositionSelect
              schema={schema}
              holder={plan.departure.destination}
              positions={plan.departure.positions}
              allowOccupied={!!plan.departure.bike}
              value={plan.departure.slotKey ?? ''}
              onChange={slot => update({ slot })}
            />
          )}
          {plan.departure.bike?.sides && (
            <BikeSide
              sides={plan.departure.bike.sides}
              value={plan.departure.bike.bikePosition}
              onChange={departurePosition => update({ departurePosition })}
            />
          )}
        </div>
      )}
    </>
  )
}

/** Whether the swap carries the recurring maintenance of the old part over to the new one. */
export function CopyIntervals({ plan, update }: Pick<FieldsProps, 'plan' | 'update'>) {
  const { t } = useTranslation()
  return (
    <Choice checked={plan.copyIntervals} onChange={copyIntervals => update({ copyIntervals })}>
      {t('workshop.editor.copyIntervals')}
    </Choice>
  )
}

export function CopyChoices({ schema, draft, plan, update }: FieldsProps) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const format = (field: Attribute, value: unknown) =>
    fieldValueText(value, field, key => optionSetOptions(schema, key), t, language) || t('gearPages.common.notSet')
  return (
    <div>
      {plan.copyable.length > 0 && (
        <Section title={t('workshop.editor.copyFields')} summary={draft.copy.length || undefined}>
          {plan.copyable.map(field => {
            const key = field.key
            const current = (plan.existing?.attributes ?? draft.identity.attributes)?.[key]
            return (
              <Choice
                key={key}
                checked={draft.copy.includes(key)}
                onChange={checked =>
                  update({ copy: checked ? [...draft.copy, key] : draft.copy.filter(k => k !== key) })
                }
              >
                {t('workshop.editor.copyValue', {
                  field: gearSchemaLabel(field, language),
                  old: format(field, current),
                  next: format(field, plan.source?.attributes?.[key]),
                })}
              </Choice>
            )
          })}
        </Section>
      )}
    </div>
  )
}
