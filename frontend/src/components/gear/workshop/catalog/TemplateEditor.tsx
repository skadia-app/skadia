import { useState } from 'react'
import ConfirmModal from '@/components/ConfirmModal'
import { componentTypeAttributes, offered, holdsParts, optionSetOptions } from '@/lib/gearSchemaHelpers'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { allowsTemplatePart, partTypeOptions } from '../editor/catalog'
import { grid, Section, SelectField, Choice } from '../editor/fields'
import { mutedClass } from '../controls'
import { fieldOptions, gearTypeOptions } from '../editor/options'
import { Picker } from '../editor/Picker'
import { FieldList, Name, Values, Remove, Add, useLabels, Defaults } from './controls'
import { key, omit, position, put, title, type Template, type Slot, type EditorProps } from './model'
import { defaultsForType } from './defaults'
import { Measurements, Tasks, Metrics } from './Rules'

interface PositionProps {
  schema: EffectiveGearSchema
  template: Template
  slot: Slot
  patch: (changes: Partial<Slot>) => void
}
function Conditions({ schema, template, slot, patch }: PositionProps) {
  const { t, label, language } = useLabels()
  const list = slot.when ?? []
  const choices = schema.attributes.filter(
    a => template.attributeKeys?.includes(a.key) && a.optionSetKey && !list.some(c => c.ref === a.key),
  )
  return (
    <Section title={t('workshop.catalog.conditions')} summary={list.length || undefined}>
      <p className={mutedClass}>{t('workshop.catalog.conditionsHelp')}</p>
      {list.map(c => {
        const field = schema.attributes.find(a => a.key === c.ref)
        const options = optionSetOptions(schema, field?.optionSetKey)
        const select = (k: string, v: string) => {
          const values = (c.values ?? []).filter(o => o !== k)
          const optionalValues = (c.optionalValues ?? []).filter(o => o !== k)
          if (v === 'required') values.push(k)
          else if (v === 'optional') optionalValues.push(k)
          patch({ when: list.map(item => (item === c ? { ...c, values, optionalValues } : item)) })
        }
        return (
          <fieldset key={c.ref} className="min-w-0 space-y-1">
            <legend className="font-medium">{field ? label(field) : t('workshop.catalog.unknownField')}</legend>
            <div className={grid}>
              {options.map(o => (
                <SelectField
                  key={o.key}
                  label={label(o)}
                  value={
                    c.values?.includes(o.key) ? 'required' : c.optionalValues?.includes(o.key) ? 'optional' : 'excluded'
                  }
                  onChange={next => select(o.key, next)}
                >
                  {['required', 'optional', 'excluded'].map(k => (
                    <option key={k} value={k}>
                      {t('workshop.catalog.' + k)}
                    </option>
                  ))}
                </SelectField>
              ))}
            </div>
            <Remove onClick={() => patch({ when: list.filter(item => item !== c) })} />
          </fieldset>
        )
      })}
      <Picker
        label={t('workshop.catalog.addCondition')}
        value=""
        options={fieldOptions(schema, choices, language, t)}
        onChange={ref => patch({ when: [...list, { ref, values: [] }] })}
      />
    </Section>
  )
}
function Constraints({ schema, template, slot, patch }: PositionProps) {
  const { t, local, language } = useLabels()
  const component = defaultsForType(schema, slot.componentType)
  const options = template.slots.filter(s => s.key !== slot.key)
  const children = offered(schema.templates, slot.template).filter(
    t => t.componentType === slot.componentType && t.key !== template.key,
  )
  const nested = children?.find(t => t.key === slot.template)
  const alternatives = Array.from(new Set(template.slots.flatMap(s => (s.alternative ? [s.alternative] : []))))
  return (
    <>
      <SelectField
        label={t('workshop.catalog.group')}
        value={slot.group ?? ''}
        onChange={v => patch({ group: v || undefined })}
      >
        <option value="">{t('gearPages.common.notSet')}</option>
        {Object.entries(template.groups ?? {}).map(([k, v]) => (
          <option key={k} value={k}>
            {local(v)}
          </option>
        ))}
      </SelectField>
      {component.behavior === 'fill' ? (
        <fieldset className="min-w-0">
          <legend>{t('workshop.catalog.closure')}</legend>
          <Values
            options={options
              .filter(s => defaultsForType(schema, s.componentType).behavior !== 'fill')
              .map(s => ({ key: s.key, name: position(s, schema, language) }))}
            value={slot.requiresClosed}
            onChange={requiresClosed => patch({ requiresClosed })}
          />
        </fieldset>
      ) : (
        <Choice checked={!!slot.multiple} onChange={multiple => patch({ multiple })}>
          {t('workshop.catalog.multiple')}
        </Choice>
      )}
      <SelectField
        label={t('workshop.catalog.exclusive')}
        value={slot.alternative ?? ''}
        onChange={k => patch({ alternative: k === 'new' ? key() : k || undefined })}
      >
        <option value="">{t('gearPages.common.notSet')}</option>
        {alternatives.map(k => (
          <option key={k} value={k}>
            {template.slots
              .filter(s => s.alternative === k)
              .map(s => position(s, schema, language))
              .join(' / ')}
          </option>
        ))}
        <option value="new">{t('workshop.catalog.addAlternative')}</option>
      </SelectField>
      {component.speedAttribute && (
        <Picker
          label={t('workshop.catalog.speed')}
          value={slot.speedAttribute ?? ''}
          empty={t('gearPages.common.notSet')}
          options={fieldOptions(
            schema,
            schema.attributes.filter(a => a.valueType === 'number' && template.attributeKeys?.includes(a.key)),
            language,
            t,
          )}
          onChange={v => patch({ speedAttribute: v || undefined })}
        />
      )}
      {(slot.template || !!children?.length) && (
        <SelectField
          label={t('workshop.editor.template')}
          value={slot.template ?? ''}
          onChange={v => patch({ template: v || undefined, projects: undefined, omits: undefined })}
        >
          <option value="">{t('workshop.editor.noTemplate')}</option>
          {children?.map(t => (
            <option key={t.key} value={t.key}>
              {title(t, language)}
            </option>
          ))}
        </SelectField>
      )}
      {nested && (
        <Section title={t('workshop.catalog.projections')}>
          <div className={grid}>
            {nested.slots?.map(child => (
              <SelectField
                key={child.key}
                label={position(child, schema, language)}
                value={slot.projects?.[child.key] ?? ''}
                onChange={v =>
                  patch({ projects: v ? { ...slot.projects, [child.key]: v } : omit(slot.projects, child.key) })
                }
              >
                <option value="">{t('gearPages.common.notSet')}</option>
                {slot.projects?.[child.key] && !options.some(s => s.key === slot.projects?.[child.key]) && (
                  <option value={slot.projects[child.key]}>
                    {[position(child, schema, language), position(slot, schema, language)].join(' · ')}
                  </option>
                )}
                {options
                  .filter(s => s.componentType === child.componentType && !!s.multiple === !!child.multiple)
                  .map(s => (
                    <option key={s.key} value={s.key}>
                      {position(s, schema, language)}
                    </option>
                  ))}
              </SelectField>
            ))}
          </div>
        </Section>
      )}
    </>
  )
}
function Position({ schema, template, slot, patch, remove }: PositionProps & { remove: () => void }) {
  const { t, language, label, local } = useLabels()
  const name = position(slot, schema, language)
  const [confirm, setConfirm] = useState<Partial<Slot>>()
  const inherited = defaultsForType(schema, slot.componentType)
  function changeType(componentType: string) {
    const other = componentTypeAttributes(schema, componentType, 'all')
    const values = Object.entries(slot.attributeDefaults ?? {})
    const kept = values.filter(([key]) => other.some(a => a.key === key))
    const next = {
      componentType,
      template: undefined,
      projects: undefined,
      omits: undefined,
      speedAttribute: undefined,
      requiresClosed: undefined,
      attributeDefaults: Object.fromEntries(kept),
    }
    if (slot.template || slot.speedAttribute || slot.requiresClosed?.length || kept.length !== values.length)
      setConfirm(next)
    else patch(next)
  }
  const group = slot.group ? local(template.groups?.[slot.group]) : ''
  const fields = componentTypeAttributes(schema, slot.componentType, slot.attributeDefaults)
  const component = schema.componentTypes?.find(c => c.key === slot.componentType)
  return (
    <Section
      title={[group, name].filter(Boolean).join(' · ') || t('workshop.editor.slot')}
      open={!slot.componentType}
      lazy
    >
      <div className={grid}>
        <Picker
          label={t('gearPages.form.type')}
          value={slot.componentType}
          options={partTypeOptions(schema, language, t, slot.componentType).filter(
            type => type.key === slot.componentType || allowsTemplatePart(schema, template, type.key),
          )}
          onChange={changeType}
        />
        <Name
          label={t('workshop.editor.slot')}
          value={slot.labels ?? component?.labels ?? { de: component?.labelDe ?? '' }}
          onChange={labels => patch({ labels })}
        />
      </div>
      {slot.componentType && (
        <>
          <Constraints schema={schema} template={template} slot={slot} patch={patch} />
          <Conditions schema={schema} template={template} slot={slot} patch={patch} />
          <Defaults
            schema={schema}
            fields={fields}
            value={slot.attributeDefaults}
            onChange={attributeDefaults => patch({ attributeDefaults })}
          />
          <Measurements
            schema={schema}
            inherited={inherited.measurements}
            value={slot.measurements}
            onChange={measurements => patch({ measurements })}
          />
          <Tasks inherited={inherited.tasks} value={slot.tasks} onChange={tasks => patch({ tasks })} />
        </>
      )}
      <Remove onClick={remove} />
      {confirm && (
        <ConfirmModal
          title={t('workshop.editor.changeType', {
            type: label(schema.componentTypes!.find(c => c.key === confirm.componentType)!),
          })}
          message={t('workshop.catalog.typeReset')}
          onConfirm={() => {
            patch(confirm)
            setConfirm(undefined)
          }}
          onClose={() => setConfirm(undefined)}
        />
      )}
    </Section>
  )
}

export function TemplateEditor({ schema, draft, change, template }: EditorProps & { template: Template }) {
  const { t, language } = useLabels()
  const patch = (changes: Partial<Template>) =>
    change({ ...draft, templates: put(draft.templates, { ...template, ...changes }) })
  const slots = template.slots ?? []
  return (
    <>
      <Name label={t('gearPages.form.name')} value={template.labels} onChange={labels => patch({ labels })} />
      <Picker
        label={t('workshop.catalog.target')}
        value={
          template.gearType
            ? 'gear/' + template.gearType
            : template.componentType
              ? 'part/' + template.componentType
              : ''
        }
        options={[
          ...gearTypeOptions(schema, language, template.gearType)
            .filter(g => holdsParts(g.defaultAssignmentRoleKey))
            .map(g => ({ ...g, key: 'gear/' + g.key })),
          ...partTypeOptions(schema, language, t, template.componentType)
            .filter(c => defaultsForType(schema, c.key).behavior !== 'fill')
            .map(c => ({ ...c, key: 'part/' + c.key })),
        ]}
        onChange={target => {
          const [kind, selected] = target.split('/')
          patch({
            gearType: kind === 'gear' ? selected : undefined,
            componentType: kind === 'part' ? selected : undefined,
          })
        }}
      />
      <Section title={t('workshop.catalog.groups')} summary={Object.keys(template.groups ?? {}).length || undefined}>
        {Object.entries(template.groups ?? {}).map(([id, labels]) => (
          <div key={id} className="space-y-1">
            <Name
              label={t('workshop.catalog.group')}
              value={labels}
              onChange={v => patch({ groups: { ...template.groups, [id]: v } })}
            />
            <Remove
              onClick={() =>
                patch({
                  groups: omit(template.groups, id),
                  slots: slots.map(s => (s.group === id ? { ...s, group: undefined } : s)),
                })
              }
            />
          </div>
        ))}
        <Add onClick={() => patch({ groups: { ...template.groups, [key()]: { de: '' } } })}>
          {t('workshop.catalog.addGroup')}
        </Add>
      </Section>
      <Section title={t('workshop.catalog.inputs')} summary={template.attributeKeys?.length || undefined}>
        <FieldList
          schema={schema}
          selected={template.attributeKeys}
          onChange={attributeKeys => patch({ attributeKeys })}
        />
      </Section>
      <Metrics value={template.metrics} onChange={metrics => patch({ metrics })} />
      <Tasks value={template.tasks} onChange={tasks => patch({ tasks })} />
      <h3 className="text-base font-semibold">{t('workshop.catalog.positions')}</h3>
      {slots.map(slot => (
        <Position
          key={slot.key}
          schema={schema}
          template={template}
          slot={slot}
          patch={changes => patch({ slots: put(slots, { ...slot, ...changes }) })}
          remove={() => patch({ slots: slots.filter(s => s.key !== slot.key) })}
        />
      ))}
      <Add onClick={() => patch({ slots: [...slots, { key: key(), componentType: '' }] })}>
        {t('workshop.catalog.addPosition')}
      </Add>
    </>
  )
}
