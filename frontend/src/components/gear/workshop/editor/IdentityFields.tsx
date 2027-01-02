import { DictationTextarea } from '@/components/dictation/DictationTextarea'
import { type ReactNode, useEffect, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { deepEqual } from '@/lib/deepEqual'
import { isEmptyValue } from '@/lib/emptyValue'
import { unitLabel, weightLabel } from '@/lib/technicalUnits'
import { useUser } from '@/providers/UserProvider'
import { Plus } from 'lucide-react'
import type { WorkshopIdentityInput } from '@/api/workshop'
import ConfirmModal from '@/components/ConfirmModal'
import WeightInput from '@/components/gear/inputs/WeightInput'
import SearchableEnumInput from '@/components/gear/inputs/SearchableEnumInput'
import RecursiveSubfieldRenderer from '@/components/gear/RecursiveSubfieldRenderer'
import { supportedLanguageFrom, localizeString } from '@/i18n/localizedString'
import { gearSchemaLabel, offered, optionSetOptions } from '@/lib/gearSchemaHelpers'
import {
  partDefaults,
  partTypeOptions,
  technicalFields,
  templatesFor,
  typeDefaults,
  withRecorded,
  withType,
} from './catalog'
import { grid, Section, SelectField, type FieldsProps } from './fields'
import { fieldClass, inputClass, linkButtonClass, mutedClass } from '../controls'
import { type CatalogChange, OwnTypeForm, ownType, rememberFields } from './OwnType'
import { Picker } from './Picker'
import { presetOptions } from './options'
import { formatLocalDay } from '../dates'
import { IdentityCodeFields, LinksEditor } from '../IdentityExtras'
import { NumberField } from '../NumberField'
import { identityCodeLabels, identityCodesFor, isIdentityCodeKey } from '../identityCodes'
import { usePartActionLabel } from '../usePartActionLabel'
import { remoteFunctionsKey, remoteFunctionsOf } from './remoteValues'
import { RemoteFunctionField, withRemoteSearchAliases } from './remoteFunctions'
import { newUuid } from '@/lib/uuid'

type FreeField = NonNullable<WorkshopIdentityInput['freeFields']>[number]
function ExtraField({
  field,
  change,
  remove,
}: {
  field: FreeField
  change: (f: FreeField) => void
  remove: () => void
}) {
  const { t } = useTranslation()
  return (
    <div className="space-y-1">
      <div className={grid}>
        <label className={fieldClass}>
          {t('workshop.editor.fieldName')}
          <input
            className={inputClass}
            value={field.label}
            required
            onChange={e => change({ ...field, label: e.target.value })}
          />
        </label>
        {typeof field.value === 'boolean' ? (
          <SelectField
            label={t('workshop.editor.fieldValue')}
            value={String(field.value)}
            onChange={v => change({ ...field, value: v === 'true' })}
          >
            <option value="true">{t('gearPages.form.yes')}</option>
            <option value="false">{t('gearPages.form.no')}</option>
          </SelectField>
        ) : (
          <label className={fieldClass}>
            {t('workshop.editor.fieldValue')} {field.unit && unitLabel(field.unit, t)}
            {typeof field.value === 'number' || field.value === null ? (
              <NumberField
                className={inputClass}
                signed
                required
                value={String(field.value ?? '')}
                onChange={text =>
                  change({ ...field, value: text && Number.isFinite(Number(text)) ? Number(text) : null })
                }
              />
            ) : (
              <input
                className={inputClass}
                value={String(field.value ?? '')}
                required
                onChange={e => change({ ...field, value: e.target.value })}
              />
            )}
          </label>
        )}
      </div>
      <button className={linkButtonClass} type="button" data-edits onClick={remove}>
        {t('gearPages.actions.remove')}
      </button>
    </div>
  )
}

export function IdentityFields({
  schema,
  draft,
  plan,
  update,
  onCatalog,
  children,
}: FieldsProps & {
  onCatalog?: CatalogChange
  /** Shown right after the type and the name. */
  children?: ReactNode
}) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const actionLabel = usePartActionLabel()
  const { units } = useUser()
  const uid = useId()
  const [confirm, setConfirm] = useState<{ next: WorkshopIdentityInput; lost: string[]; kept: string[] }>()
  const identity = draft.identity
  const attributes = identity.attributes ?? {}
  const extras = identity.freeFields ?? []
  const patch = (changes: Partial<WorkshopIdentityInput>) => update({ identity: { ...identity, ...changes } })
  // A field the catalog hides stays while its stored value is edited.
  const [stored] = useState(attributes)
  // A part keeps the template, fields and options that have since been deleted.
  const catalogFor = (input: WorkshopIdentityInput) => withRecorded(schema, plan.isNew ? undefined : plan.source, input)
  const catalog = catalogFor(identity)
  const fields = technicalFields(catalog, { ...identity, attributes: { ...attributes, ...stored } })
  const templates = offered(templatesFor(catalog, identity.typeKey), identity.templateKey)
  const [ownForm, setOwnForm] = useState(false)
  // Catalog changes are saved on their own; the draft follows once the schema has them.
  const [pendingType, setPendingType] = useState<string>()
  const [pendingFields, setPendingFields] = useState<Map<string, string>>()
  const catalogEditable = !!onCatalog && plan.isNew
  const types = partTypeOptions(schema, language, t, identity.typeKey)
  const searchTypes = withRemoteSearchAliases(types, language)
  const hasRemoteFunctions = fields.some(field => field.key === remoteFunctionsKey)
  const setRemoteFunctions = (values: string[]) =>
    update({
      identity: { ...identity, attributes: { ...attributes, [remoteFunctionsKey]: values } },
      remoteFunctionsManuallySet: true,
    })
  function choose(key: string) {
    const option = searchTypes.find(type => type.key === key)
    const typeKey = option?.aliasFor ?? key
    const proposed = option?.suggestedFunctions
    if (typeKey === identity.typeKey) {
      if (proposed && plan.isNew && !draft.remoteFunctionsManuallySet) {
        patch({ attributes: { ...attributes, [remoteFunctionsKey]: proposed } })
      }
      return
    }
    const next = withType(schema, typeKey)
    request({
      ...identity,
      ...next,
      attributes: proposed ? { ...next.attributes, [remoteFunctionsKey]: proposed } : next.attributes,
      name: identity.name,
      condition: partDefaults(schema, typeKey).behavior === 'fill' ? 'new' : identity.condition,
      scope: undefined,
      presetGearTypeKey: undefined,
    })
  }
  const alternative = plan.intent === 'swap' && plan.oldSlot?.alternative
  const alternateTypes = alternative
    ? (plan.srcParent?.identity?.definition.template?.slots?.flatMap(slot => {
        if (slot.alternative !== alternative || slot.componentType === identity.typeKey) return []
        const type = types.find(t => t.key === slot.componentType)
        return type ? [type] : []
      }) ?? [])
    : []
  function apply(next: WorkshopIdentityInput) {
    update({
      identity: next,
      remoteFunctionsManuallySet: next.typeKey === identity.typeKey && draft.remoteFunctionsManuallySet,
      children: {},
      slot: '',
      swapSlot: '',
      bikePosition: undefined,
      departurePosition: undefined,
      copy: [],
      copyIntervals: undefined,
      setupConfirmed: false,
    })
    setConfirm(undefined)
  }
  function request(next: WorkshopIdentityInput) {
    const allowed = technicalFields(catalogFor(next), {
      ...next,
      attributes: { ...attributes, ...next.attributes },
    }).map(a => a.key)
    const lost: string[] = []
    const kept: string[] = []
    const values = { ...next.attributes }
    // What the catalog filled in for the former type was never entered; the new type brings its own.
    const prefilled = plan.isNew && next.typeKey !== identity.typeKey ? typeDefaults(schema, identity.typeKey) : {}
    for (const [key, value] of Object.entries(attributes)) {
      if (isEmptyValue(value) || key === 'serial_number') continue
      if (Object.hasOwn(prefilled, key) && deepEqual(value, prefilled[key])) continue
      // Trade item and part numbers belong to every part type.
      if (isIdentityCodeKey(key)) {
        values[key] = value
        continue
      }
      const field = fields.find(a => a.key === key) ?? schema.attributes.find(a => a.key === key)
      const label = field ? gearSchemaLabel(field, language) : key
      if (allowed.includes(key)) {
        values[key] = value
        kept.push(label)
      } else lost.push(label)
    }
    if (identity.presetGearTypeKey && !next.presetGearTypeKey) lost.push(t('gearZones.componentDetail.presetGearType'))
    const candidate = { ...next, attributes: values }
    if (lost.length || kept.length) setConfirm({ next: candidate, lost, kept })
    else apply(candidate)
  }
  useEffect(() => {
    if (!pendingType || !schema.componentTypes?.some(type => type.key === pendingType)) return
    setPendingType(undefined)
    choose(pendingType)
  }, [pendingType, schema])
  useEffect(() => {
    if (!pendingFields) return
    const known = new Set(fields.map(field => field.key))
    if (![...pendingFields.values()].every(key => known.has(key))) return
    setPendingFields(undefined)
    const values = { ...attributes }
    for (const field of extras) {
      const key = pendingFields.get(field.key)
      if (!key) continue
      values[key] = field.unitGroup ? { value: field.value, unit: field.unit } : field.value
    }
    patch({ attributes: values, freeFields: extras.filter(field => !pendingFields.has(field.key)) })
  }, [pendingFields, schema])
  function createType(input: { name: string; parentKey?: string; fields: string[] }) {
    const { key, add } = ownType(input, language)
    setOwnForm(false)
    onCatalog?.(add, () => setPendingType(key))
  }
  function remember() {
    const { keys, add } = rememberFields(identity.typeKey, extras, language)
    if (keys.size) onCatalog?.(add, () => setPendingFields(keys))
  }
  const typeLabel = (key: string) => types.find(t => t.key === key)?.displayLabel ?? t('workshop.parts.unknownType')
  const codes = identityCodesFor('part')
  const summary = [
    identity.brand,
    identity.model,
    ...codes.filter(key => !isEmptyValue(attributes[key])).map(key => t(identityCodeLabels[key])),
    ...fields
      .filter(a => a.key !== remoteFunctionsKey && !isEmptyValue(attributes[a.key]))
      .map(a => gearSchemaLabel(a, language)),
    ...extras.map(f => f.label),
    identity.presetGearTypeKey && t('gearZones.componentDetail.presetGearType'),
  ]
    .filter(Boolean)
    .join(' · ')
  const filled = partDefaults(schema, identity.typeKey).behavior === 'fill'
  return (
    <>
      {alternateTypes.length > 0 && (
        <div className="flex flex-wrap gap-2">
          {alternateTypes.map(type => (
            <button
              type="button"
              data-edits
              className={linkButtonClass}
              key={type.key}
              onClick={() => choose(type.key)}
            >
              {actionLabel('swap', plan.source, type.key)}
            </button>
          ))}
        </div>
      )}
      <div className={grid}>
        <div className={fieldClass} data-error="type">
          <label htmlFor={uid}>{t('gearPages.form.type')}</label>
          <SearchableEnumInput
            id={uid}
            options={searchTypes}
            value={identity.typeKey}
            placeholder={t('gearPages.form.searchType')}
            onChange={choose}
            compact
          />
          {catalogEditable && !ownForm && (
            <button type="button" className={`${linkButtonClass} justify-self-start`} onClick={() => setOwnForm(true)}>
              <Plus aria-hidden className="size-4" />
              {t('workshop.editor.ownType.open')}
            </button>
          )}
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
      {ownForm && <OwnTypeForm schema={schema} onCreate={createType} onCancel={() => setOwnForm(false)} />}
      {hasRemoteFunctions && (
        <RemoteFunctionField schema={catalog} value={remoteFunctionsOf(identity)} onChange={setRemoteFunctions} />
      )}
      {children}
      <div>
        <Section title={t('workshop.editor.technical')} summary={summary}>
          {templates.length > 0 && (
            <SelectField
              label={t('workshop.editor.template')}
              value={identity.templateKey ?? ''}
              onChange={v => request({ ...identity, templateKey: v || undefined, attributes: {} })}
            >
              <option value="">{t('workshop.editor.noTemplate')}</option>
              {templates.map(template => (
                <option key={template.key} value={template.key}>
                  {localizeString(template.labels, language)}
                </option>
              ))}
            </SelectField>
          )}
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
              subfields={fields.filter(field => field.key !== remoteFunctionsKey)}
              values={attributes}
              prefix={uid}
              depth={0}
              resolveOptions={key => optionSetOptions(catalog, key)}
              evalCtx={{ self: attributes, component: attributes, gear: plan.parent?.attributes }}
              // A cleared number keeps its unit here; what is empty is left out when the part is sent.
              onChange={(key, value) => patch({ attributes: { ...attributes, [key]: value } })}
            />
            {extras.map(field => (
              <ExtraField
                key={field.key}
                field={field}
                change={next => patch({ freeFields: extras.map(f => (f === field ? next : f)) })}
                remove={() => patch({ freeFields: extras.filter(f => f !== field) })}
              />
            ))}
            <div className="flex flex-wrap gap-x-4">
              <button
                className={linkButtonClass}
                type="button"
                onClick={() => patch({ freeFields: [...extras, { key: 'field_' + newUuid(), label: '', value: '' }] })}
              >
                <Plus aria-hidden className="size-4" />
                {t('workshop.editor.addField')}
              </button>
              {catalogEditable && identity.typeKey && extras.some(field => field.label.trim()) && (
                <button className={linkButtonClass} type="button" onClick={remember}>
                  {t('workshop.editor.ownType.remember', { type: typeLabel(identity.typeKey) })}
                </button>
              )}
            </div>
          </div>
          {(!filled || identity.presetGearTypeKey) && (
            <div>
              <Picker
                label={t('gearZones.componentDetail.presetGearType')}
                value={identity.presetGearTypeKey ?? ''}
                empty={t('gearZones.componentDetail.presetGearTypeNone')}
                options={presetOptions(catalog, identity, language)}
                onChange={v => patch({ presetGearTypeKey: v || undefined })}
              />
              <p className={`mt-1 ${mutedClass}`}>{t('gearZones.componentDetail.presetGearTypeHelp')}</p>
            </div>
          )}
          <div className={fieldClass}>
            <label htmlFor={`${uid}-notes`}>{t('gearPages.form.notes')}</label>
            <DictationTextarea
              id={`${uid}-notes`}
              className={inputClass}
              value={identity.notes ?? ''}
              onChange={e => patch({ notes: e.target.value })}
            />
          </div>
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
      {confirm && (
        <ConfirmModal
          title={t('workshop.editor.changeType', { type: typeLabel(confirm.next.typeKey) })}
          message={[
            ...(confirm.kept.length ? [t('workshop.editor.kept', { fields: confirm.kept.join(', ') })] : []),
            ...(confirm.lost.length ? [t('workshop.editor.lost', { fields: confirm.lost.join(', ') })] : []),
          ]}
          confirmClass={confirm.lost.length ? undefined : 'bg-accent-DEFAULT hover:bg-accent-600'}
          onConfirm={() => apply(confirm.next)}
          onClose={() => setConfirm(undefined)}
        />
      )}
    </>
  )
}
