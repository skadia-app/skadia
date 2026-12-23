import { type ReactNode, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { isEmptyValue } from '@/lib/emptyValue'
import { weightLabel } from '@/lib/technicalUnits'
import { useUser } from '@/providers/UserProvider'
import type { WorkshopIdentityInput } from '@/api/workshop'
import WeightInput from '@/components/gear/inputs/WeightInput'
import SearchableEnumInput from '@/components/gear/inputs/SearchableEnumInput'
import RecursiveSubfieldRenderer from '@/components/gear/RecursiveSubfieldRenderer'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { gearSchemaLabel, optionSetOptions } from '@/lib/gearSchemaHelpers'
import { partDefaults, partTypeOptions, technicalFields, withRecorded, withType } from './catalog'
import { grid, Section, SelectField, type FieldsProps } from './fields'
import { fieldClass, inputClass } from '../controls'
import { formatLocalDay } from '../dates'
import { IdentityCodeFields, LinksEditor } from '../IdentityExtras'
import { identityCodeLabels, identityCodesFor } from '../identityCodes'

export function IdentityFields({
  schema,
  draft,
  plan,
  update,
  children,
}: FieldsProps & {
  /** Shown right after the type and the name. */
  children?: ReactNode
}) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const { units } = useUser()
  const uid = useId()
  const identity = draft.identity
  const attributes = identity.attributes ?? {}
  const patch = (changes: Partial<WorkshopIdentityInput>) => update({ identity: { ...identity, ...changes } })
  // A field the catalog hides stays while its stored value is edited.
  const [stored] = useState(attributes)
  // A part keeps the template, fields and options that have since been deleted.
  const catalogFor = (input: WorkshopIdentityInput) => withRecorded(schema, plan.isNew ? undefined : plan.source, input)
  const catalog = catalogFor(identity)
  const fields = technicalFields(catalog, { ...identity, attributes: { ...attributes, ...stored } })
  const types = partTypeOptions(schema, language, t, identity.typeKey)
  function choose(key: string) {
    if (key === identity.typeKey) return
    const next = withType(schema, key)
    apply({
      ...identity,
      ...next,
      name: identity.name,
      condition: partDefaults(schema, key).behavior === 'fill' ? 'new' : identity.condition,
      scope: undefined,
      presetGearTypeKey: undefined,
    })
  }
  function apply(next: WorkshopIdentityInput) {
    update({ identity: next, children: {}, slot: '', copy: [], copyIntervals: undefined, setupConfirmed: false })
  }
  const codes = identityCodesFor('part')
  const summary = [
    identity.brand,
    identity.model,
    ...codes.filter(key => !isEmptyValue(attributes[key])).map(key => t(identityCodeLabels[key])),
    ...fields.filter(a => !isEmptyValue(attributes[a.key])).map(a => gearSchemaLabel(a, language)),
  ]
    .filter(Boolean)
    .join(' · ')
  const filled = partDefaults(schema, identity.typeKey).behavior === 'fill'
  return (
    <>
      <div className={grid}>
        <div className={fieldClass} data-error="type">
          <label htmlFor={uid}>{t('gearPages.form.type')}</label>
          <SearchableEnumInput
            id={uid}
            options={types}
            value={identity.typeKey}
            placeholder={t('gearPages.form.searchType')}
            onChange={choose}
            compact
          />
        </div>
        <label className={fieldClass} data-error="name">
          <span>{t('gearPages.form.name')}</span>
          <input
            className={inputClass}
            value={identity.name}
            required
            onChange={e => patch({ name: e.target.value })}
          />
        </label>
      </div>
      {children}
      <div>
        <Section title={t('workshop.editor.technical')} summary={summary}>
          <div className={grid}>
            {(['brand', 'model'] as const).map(key => (
              <label key={key} className={fieldClass}>
                {t('gearPages.form.' + key)}
                <input
                  className={inputClass}
                  value={identity[key] ?? ''}
                  onChange={e => patch({ [key]: e.target.value })}
                />
              </label>
            ))}
            <label className={fieldClass}>
              {weightLabel(units, t)}
              <WeightInput
                className={inputClass}
                value={identity.weightG ?? undefined}
                onChange={weightG => patch({ weightG })}
              />
            </label>
            <label className={fieldClass}>
              {t('gearPages.components.serialNumber')}
              <input
                className={inputClass}
                value={identity.serialNumber ?? ''}
                onChange={e => patch({ serialNumber: e.target.value })}
              />
            </label>
            <IdentityCodeFields
              keys={codes}
              attributes={attributes}
              inputClass={inputClass}
              onChange={next => patch({ attributes: next })}
            />
          </div>
          <div
            className="min-w-0 space-y-3 [&_input]:max-w-full [&_fieldset]:min-w-0 [&_select]:max-w-full"
            data-error="field"
          >
            <RecursiveSubfieldRenderer
              subfields={fields}
              values={attributes}
              prefix={uid}
              depth={0}
              resolveOptions={key => optionSetOptions(catalog, key)}
              evalCtx={{ self: attributes, component: attributes, gear: plan.parent?.attributes }}
              // A cleared number keeps its unit here; what is empty is left out when the part is sent.
              onChange={(key, value) => patch({ attributes: { ...attributes, [key]: value } })}
            />
          </div>
          <label className={fieldClass}>
            {t('gearPages.form.notes')}
            <textarea
              className={inputClass}
              value={identity.notes ?? ''}
              onChange={e => patch({ notes: e.target.value })}
            />
          </label>
          <LinksEditor links={identity.links ?? []} inputClass={inputClass} onChange={links => patch({ links })} />
        </Section>
        <Section
          title={t('workshop.editor.purchase')}
          summary={[
            identity.condition === 'used' ? t('workshop.editor.used') : null,
            identity.purchasedAt && (formatLocalDay(identity.purchasedAt, i18n.language) ?? identity.purchasedAt),
          ]
            .filter(Boolean)
            .join(' · ')}
        >
          <div className={grid}>
            {plan.isNew && !filled && (
              <SelectField
                label={t('workshop.editor.condition')}
                value={identity.condition ?? 'new'}
                onChange={condition => patch({ condition })}
              >
                <option value="new">{t('workshop.editor.new')}</option>
                <option value="used">{t('workshop.editor.used')}</option>
              </SelectField>
            )}
            <label className={fieldClass}>
              {t('gearPages.form.purchaseDate')}
              <input
                type="date"
                className={inputClass}
                value={identity.purchasedAt ?? ''}
                onChange={e => patch({ purchasedAt: e.target.value || undefined })}
              />
            </label>
          </div>
        </Section>
      </div>
    </>
  )
}
