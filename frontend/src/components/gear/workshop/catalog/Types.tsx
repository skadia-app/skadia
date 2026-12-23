import type { ComponentProps } from 'react'

import type { LocalizedString } from '@/i18n/localizedString'
import { gearCategoryLabel, GEAR_CATEGORY_SCOPES } from '@/lib/gearSchemaTypes'
import {
  componentTypeAttributes,
  gearTypeAttributes,
  componentTypeMap,
  optionSetOptions,
} from '@/lib/gearSchemaHelpers'
import type { PersonalCatalog } from '@/lib/gearSchema'
import type { PartDefaults, Attribute, OptionValue } from '@/lib/generatedGearSchema'
import { unitLabel } from '@/lib/technicalUnits'
import { partTypeOptions, path } from '../editor/catalog'
import { SelectField, grid, Section } from '../editor/fields'
import { mutedClass } from '../controls'
import { fieldKind, fieldOptions, gearTypeOptions } from '../editor/options'
import { Picker } from '../editor/Picker'
import { Add, Name, Values, Remove, useLabels, FieldList, Defaults } from './controls'
import {
  key,
  put,
  updateName,
  usesOptions,
  omit,
  overridesOf,
  patchOverride,
  type EditorProps,
  type Override,
  type TypeKind,
} from './model'
import { defaultsForType } from './defaults'
import { Measurements, Tasks, Metrics } from './Rules'

function Behavior({
  schema,
  typeKey,
  fields,
  value,
  onChange,
}: {
  schema: EditorProps['schema']
  typeKey: string
  fields: Attribute[]
  value: PartDefaults
  onChange: (v: PartDefaults) => void
}) {
  const { t, language } = useLabels()
  const pick = (fits: (field: Attribute) => boolean) => fieldOptions(schema, fields.filter(fits), language, t)
  const patch = (changes: PartDefaults) => onChange({ ...value, ...changes })
  const behavior = value.behavior
  return (
    <>
      <SelectField
        label={t('workshop.catalog.behavior')}
        value={behavior ?? ''}
        onChange={v =>
          patch({
            behavior: (v as PartDefaults['behavior']) || undefined,
            quantityAttribute: undefined,
            sourceGearType: undefined,
          })
        }
      >
        <option value="">{t('workshop.catalog.inherit')}</option>
        {['reusable', 'set', 'fill'].map(v => (
          <option key={v} value={v}>
            {t('workshop.catalog.' + v)}
          </option>
        ))}
      </SelectField>
      {(behavior === 'set' || behavior === 'fill') && (
        <Picker
          label={t('workshop.catalog.quantity')}
          value={value.quantityAttribute ?? ''}
          options={pick(a =>
            behavior === 'set' ? a.valueType === 'number' : a.valueType === 'unit_number' && a.unitGroup === 'volume',
          )}
          onChange={quantityAttribute => patch({ quantityAttribute })}
        />
      )}
      {behavior === 'fill' && (
        <Picker
          label={t('workshop.catalog.source')}
          value={value.sourceGearType ?? ''}
          empty={t('gearPages.common.notSet')}
          options={gearTypeOptions(schema, language, value.sourceGearType).filter(
            g => g.defaultAssignmentRoleKey === 'consumable',
          )}
          onChange={v => patch({ sourceGearType: v || undefined })}
        />
      )}
      <Section title={t('workshop.catalog.scopes')}>
        <Values
          options={GEAR_CATEGORY_SCOPES.map(k => ({ key: k, name: gearCategoryLabel(k, language) }))}
          value={value.scopes}
          onChange={scopes => patch({ scopes: scopes.length ? scopes : undefined })}
        />
      </Section>
      <Section title={t('workshop.catalog.constraints')}>
        <Picker
          label={t('workshop.catalog.speed')}
          value={value.speedAttribute ?? ''}
          empty={t('workshop.catalog.inherit')}
          options={pick(a => a.valueType === 'number')}
          onChange={v => patch({ speedAttribute: v || undefined })}
        />
        <SelectField
          label={t('workshop.catalog.rotation')}
          value={value.rotationMeasurement ?? ''}
          onChange={v => patch({ rotationMeasurement: v || undefined })}
        >
          <option value="">{t('workshop.catalog.inherit')}</option>
          {defaultsForType(schema, typeKey)
            .measurements?.filter(m => m.unit === '%' && m.direction === 'increasing')
            .map(m => (
              <option key={m.key} value={m.key}>
                {m.labels[language] ?? m.labels.de}
              </option>
            ))}
        </SelectField>
      </Section>
    </>
  )
}

type TypeProps = EditorProps & { typeKey: string }

/** An own type with what the account adds to it, or only the additions to a built-in one. */
function typeDraft<K extends TypeKind>(kind: K, { draft, change, typeKey }: TypeProps) {
  type Entry = NonNullable<PersonalCatalog[K]>[number]
  const own = (draft[kind] as Entry[] | undefined)?.find(type => type.key === typeKey)
  const overlay = overridesOf(draft, kind)[typeKey]
  const patchOwn = (changes: Partial<Entry>) =>
    own ? { ...draft, [kind]: put<Entry>(draft[kind] as Entry[], { ...own, ...changes }) } : draft
  const patchOverlay = (changes: Partial<Override>, base = draft) => change(patchOverride(base, kind, typeKey, changes))
  return {
    own,
    overlay,
    patchOverlay,
    patch: (changes: Partial<Entry>) => (own ? change(patchOwn(changes)) : patchOverlay(changes)),
    changeFields: (attributeKeys: string[]) => {
      const changes = { attributeKeys } as Partial<Entry>
      if (!own) patchOverlay(changes)
      else if (overlay?.attributeKeys?.length) patchOverlay({ attributeKeys: undefined }, patchOwn(changes))
      else change(patchOwn(changes))
    },
  }
}

type NamedType = { labels?: LocalizedString; labelDe: string; parentKey?: string }

/** The name of an own type and the type it inherits from. */
function NameAndParent<T extends NamedType>({
  own,
  choices,
  patch,
}: {
  own: T
  choices: ComponentProps<typeof Picker>['options']
  patch: (changes: Partial<T>) => void
}) {
  const { t } = useLabels()
  return (
    <>
      <Name
        label={t('gearPages.form.name')}
        value={own.labels ?? { de: own.labelDe }}
        onChange={labels => patch(updateName(own, labels))}
      />
      <Picker
        label={t('workshop.catalog.inherits')}
        value={own.parentKey ?? ''}
        empty={t('gearPages.common.notSet')}
        options={choices}
        onChange={parentKey => patch({ parentKey: parentKey || undefined } as Partial<T>)}
      />
    </>
  )
}

/** The fields a type adds and the values it presets. */
function TypeFields({
  schema,
  fields,
  type: { own, overlay, changeFields, patchOverlay },
}: {
  schema: EditorProps['schema']
  fields: Attribute[]
  type: ReturnType<typeof typeDraft>
}) {
  return (
    <>
      <FieldList
        schema={schema}
        selected={[...new Set([...(own?.attributeKeys ?? []), ...(overlay?.attributeKeys ?? [])])]}
        exclude={fields.map(a => a.key)}
        onChange={changeFields}
      />
      <Defaults
        schema={schema}
        fields={fields}
        value={overlay?.attributeDefaults}
        onChange={attributeDefaults => patchOverlay({ attributeDefaults })}
      />
    </>
  )
}

export function PartType(props: TypeProps) {
  const { schema, typeKey, PartIcon } = props
  const { t, label, language } = useLabels()
  const type = typeDraft('componentTypes', props)
  const { own, overlay, patch } = type
  const inherited = defaultsForType(schema, typeKey)
  const icons = new Map(schema.componentTypes?.flatMap(t => (t.workshop?.icon ? [[t.workshop.icon, t] as const] : [])))
  const value = overlay?.workshop ?? own?.workshop ?? {}
  const fields = componentTypeAttributes(schema, typeKey, overlay?.attributeDefaults)
  const choices = partTypeOptions(schema, language, t, own?.parentKey).filter(
    c => !path(schema.componentTypes, c.key).includes(typeKey),
  )
  const workshop = (next: PartDefaults) => {
    if (overlay?.workshop) type.patchOverlay({ workshop: next })
    else patch({ workshop: next })
  }
  return (
    <>
      {own && (
        <>
          <NameAndParent own={own} choices={choices} patch={patch} />
          <Behavior schema={schema} fields={fields} typeKey={typeKey} value={value} onChange={workshop} />
        </>
      )}
      <div className="flex items-end gap-3">
        <div className="min-w-0 grow">
          <SelectField
            label={t('workshop.catalog.icon')}
            value={value.icon ?? ''}
            onChange={icon => workshop({ ...value, icon: icon || undefined })}
          >
            <option value="">{t('workshop.catalog.inherit')}</option>
            {Array.from(icons, ([key, item]) => (
              <option key={key} value={key}>
                {label(item)}
              </option>
            ))}
          </SelectField>
        </div>
        {PartIcon && (
          <div className="pb-2">
            <PartIcon icon={value.icon} typeKey={typeKey} types={componentTypeMap(schema)} />
          </div>
        )}
      </div>
      <TypeFields schema={schema} fields={fields} type={type} />
      <Metrics
        value={value.metrics}
        onChange={metrics => workshop({ ...value, metrics: metrics.length ? metrics : undefined })}
      />
      <Measurements
        schema={schema}
        inherited={inherited.measurements}
        value={value.measurements}
        onChange={measurements => workshop({ ...value, measurements })}
      />
      <Tasks inherited={inherited.tasks} value={value.tasks} onChange={tasks => workshop({ ...value, tasks })} />
      <Section title={t('workshop.catalog.synonyms')}>
        {value.synonyms?.map((s, i) => (
          <div key={i} className="space-y-1">
            <Name
              label={t('workshop.catalog.synonym')}
              value={s}
              onChange={labels => workshop({ ...value, synonyms: value.synonyms?.map(v => (v === s ? labels : v)) })}
            />
            <Remove onClick={() => workshop({ ...value, synonyms: value.synonyms?.filter(v => v !== s) })} />
          </div>
        ))}
        <Add onClick={() => workshop({ ...value, synonyms: [...(value.synonyms ?? []), { de: '' }] })}>
          {t('workshop.catalog.synonym')}
        </Add>
      </Section>
    </>
  )
}

export function EquipmentType(props: TypeProps) {
  const { schema, typeKey } = props
  const { t, label, language } = useLabels()
  const type = typeDraft('gearTypes', props)
  const { own, overlay, patch } = type
  const fields = gearTypeAttributes(schema, typeKey, overlay?.attributeDefaults)
  return (
    <>
      {own && (
        <>
          <NameAndParent
            own={own}
            choices={gearTypeOptions(schema, language, own.parentKey).filter(
              g => !path(schema.gearTypes, g.key).includes(typeKey),
            )}
            patch={patch}
          />
          <div className={grid}>
            <SelectField
              label={t('workshop.catalog.scope')}
              value={own.scope ?? ''}
              onChange={scope => patch({ scope })}
            >
              <option value="">{t('workshop.catalog.inherit')}</option>
              {GEAR_CATEGORY_SCOPES.map(k => (
                <option key={k} value={k}>
                  {gearCategoryLabel(k, language)}
                </option>
              ))}
            </SelectField>
            <SelectField
              label={t('workshop.catalog.assignment')}
              value={own.defaultAssignmentRoleKey ?? ''}
              onChange={defaultAssignmentRoleKey => patch({ defaultAssignmentRoleKey })}
            >
              <option value="">{t('workshop.catalog.inherit')}</option>
              {schema.assignmentRoles.map(r => (
                <option key={r.key} value={r.key}>
                  {label(r)}
                </option>
              ))}
            </SelectField>
          </div>
        </>
      )}
      <TypeFields schema={schema} fields={fields} type={type} />
    </>
  )
}

function depth(field: Attribute): number {
  return !field.subfields?.length ? 0 : 1 + Math.max(...field.subfields.map(depth))
}

export function AttributeEditor({
  schema,
  draft,
  change,
  typeKey,
  promoted,
}: TypeProps & { promoted?: { type: string; name: string } }) {
  const { t, label, language } = useLabels()
  const own = draft.attributes?.find(a => a.key === typeKey)
  const field = schema.attributes.find(a => a.key === typeKey)
  if (!field) return null
  const parent =
    promoted &&
    (schema.componentTypes?.find(c => c.key === promoted.type) ?? schema.gearTypes.find(g => g.key === promoted.type))
  const setKey = field.optionSetKey
  const set = setKey && draft.optionSets?.find(s => s.key === setKey)
  const options = set ? set.options : setKey ? draft.optionValues?.[setKey] : undefined
  const patch = (changes: Partial<Attribute>) =>
    change({ ...draft, attributes: put(draft.attributes, { ...field, ...changes }) })
  const choices = (next: OptionValue[]) => {
    if (!setKey) return
    if (set) change({ ...draft, optionSets: put(draft.optionSets, { ...set, options: next }) })
    else change({ ...draft, optionValues: { ...draft.optionValues, [setKey]: next } })
  }
  const kinds = [
    'string',
    'boolean',
    'number',
    'unit_number',
    'enum',
    'enum_with_freetext',
    'search_enum',
    'multi_enum',
    'object',
  ]
  return (
    <>
      {own && (
        <>
          <Name
            label={t('workshop.editor.fieldName')}
            value={own.labels ?? { de: own.labelDe }}
            onChange={labels => patch(updateName(own, labels))}
          />
          {promoted && parent ? (
            <p className={mutedClass}>{t('workshop.catalog.promoted', { type: label(parent), name: promoted.name })}</p>
          ) : (
            <>
              <SelectField
                label={t('workshop.catalog.fieldType')}
                value={field.valueType}
                onChange={valueType => {
                  const next = {
                    ...field,
                    valueType,
                    unitGroup: undefined,
                    allowedUnits: undefined,
                    optionSetKey: undefined,
                    subfields: undefined,
                  }
                  if (!valueType.includes('enum')) {
                    const attributes = put(draft.attributes, next)
                    if (set && setKey && !attributes.some(a => usesOptions(a, setKey))) {
                      change({
                        ...draft,
                        attributes,
                        optionSets: draft.optionSets?.filter(o => o.key !== setKey),
                        optionValues: omit(draft.optionValues, setKey),
                      })
                    } else patch(next)
                    return
                  }
                  const id = setKey ?? key()
                  change({
                    ...draft,
                    attributes: put(draft.attributes, { ...next, optionSetKey: id }),
                    optionSets: setKey ? draft.optionSets : put(draft.optionSets, { key: id, options: [] }),
                  })
                }}
              >
                {kinds.includes(field.valueType) ? (
                  kinds.map(k => (
                    <option key={k} value={k}>
                      {fieldKind(k, t)}
                    </option>
                  ))
                ) : (
                  <option value={field.valueType}>{fieldKind(field.valueType, t)}</option>
                )}
              </SelectField>
              {(field.valueType === 'object' || field.valueType === 'geometry') && (
                <>
                  <p className={mutedClass}>{t('workshop.catalog.subfields')}</p>
                  <FieldList
                    schema={schema}
                    selected={field.subfields?.map(f => f.key)}
                    exclude={schema.attributes.filter(f => f.key === field.key || depth(f) >= 5).map(f => f.key)}
                    onChange={keys =>
                      patch({
                        subfields: keys.map(
                          k =>
                            field.subfields?.find(f => f.key === k) ??
                            structuredClone(schema.attributes.find(f => f.key === k)!),
                        ),
                      })
                    }
                  />
                </>
              )}
              {field.valueType === 'unit_number' && (
                <>
                  <SelectField
                    label={t('workshop.catalog.unitGroup')}
                    value={field.unitGroup ?? ''}
                    onChange={unitGroup => patch({ unitGroup, allowedUnits: undefined })}
                  >
                    <option value="" disabled>
                      {t('workshop.editor.choose')}
                    </option>
                    {schema.unitGroups?.map(u => (
                      <option key={u.key} value={u.key}>
                        {label(u)}
                      </option>
                    ))}
                  </SelectField>
                  <Values
                    options={
                      schema.unitGroups
                        ?.find(u => u.key === field.unitGroup)
                        ?.allowedUnits.map(k => ({ key: k, name: unitLabel(k, t) })) ?? []
                    }
                    value={field.allowedUnits}
                    onChange={allowedUnits => patch({ allowedUnits })}
                  />
                </>
              )}
            </>
          )}
        </>
      )}
      {setKey && (
        <>
          <p className={mutedClass}>{t('workshop.catalog.options')}</p>
          {options?.map(option => (
            <div key={option.key} className="space-y-1">
              <Name
                label={t('workshop.catalog.option')}
                value={option.labels ?? { de: option.labelDe }}
                onChange={labels => choices(put(options, updateName(option, labels)))}
              />
              <Remove onClick={() => choices(options.filter(o => o.key !== option.key))} />
            </div>
          ))}
          <Add onClick={() => choices([...(options ?? []), { key: key(), labels: { de: '' }, labelDe: '' }])}>
            {t('workshop.catalog.addOption')}
          </Add>
        </>
      )}
      {own && (
        <Section title={t('workshop.catalog.visibility')}>
          <Picker
            label={t('workshop.catalog.field')}
            value={field.showWhen?.field ?? ''}
            empty={t('workshop.catalog.always')}
            options={fieldOptions(
              schema,
              schema.attributes.filter(a => a.key !== typeKey && a.optionSetKey && a.valueType !== 'multi_enum'),
              language,
              t,
            )}
            onChange={f => patch({ showWhen: f ? { field: f, value: '' } : undefined })}
          />
          {field.showWhen && (
            <SelectField
              label={t('workshop.editor.fieldValue')}
              value={field.showWhen.value}
              onChange={value => patch({ showWhen: { field: field.showWhen!.field, value } })}
            >
              <option disabled value="">
                {t('workshop.editor.choose')}
              </option>
              {optionSetOptions(schema, schema.attributes.find(a => a.key === field.showWhen?.field)?.optionSetKey).map(
                o => (
                  <option key={o.key} value={o.key}>
                    {label(o)}
                  </option>
                ),
              )}
            </SelectField>
          )}
        </Section>
      )}
    </>
  )
}
