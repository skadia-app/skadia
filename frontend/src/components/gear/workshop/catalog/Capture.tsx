import { ChevronLeft } from 'lucide-react'
import type { Attribute } from '@/lib/generatedGearSchema'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { isRemovedType, optionSetOptions } from '@/lib/gearSchemaHelpers'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { defaultsFor } from '../editor/catalog'
import type { WorkshopRow } from '@/api/workshop'
import { SelectField, Section, rowTitle, useRowTitles } from '../editor/fields'
import { linkButtonClass, mutedClass, secondaryClass, PrimaryAction } from '../controls'
import { fieldValueText, withUnit } from '../partFields'
import {
  capturedLayout,
  type Choices,
  chosenRules,
  type Definitions,
  type FreeField,
  fromInventory,
  hasConflictingDefaults,
  type ImportOptions,
  type Source,
  sources,
} from './capture'
import { Values, useLabels } from './controls'
import type { CaptureDraft } from './drafts'
import { type FactContext, positionFacts, taskRule } from './facts'
import type { Slot, Template } from './model'
import { targetKey } from '../rows'
import { bikePositionLabel } from '../partPresentation'

export interface CaptureProps {
  definitions?: Definitions
  schema: EffectiveGearSchema
  draft: CaptureDraft
  onDraft: (draft: CaptureDraft) => void
  equipment: readonly WorkshopRow[]
  inventory: readonly WorkshopRow[]
  onCancel: () => void
  onCreate: (templates: Template[]) => void
  onPromote: (row: WorkshopRow, field: FreeField) => void
}
export function Capture({
  schema,
  draft,
  onDraft,
  equipment,
  inventory,
  onCancel,
  onCreate,
  onPromote,
  definitions,
}: CaptureProps) {
  const { t, language, label, local } = useLabels()
  const display = (value: unknown, field?: Attribute) =>
    fieldValueText(value, field, key => optionSetOptions(schema, key), t, language)
  const { selected, choices } = draft
  const setChoices = (choices: Choices) => onDraft({ ...draft, choices })
  const pool = [...equipment, ...inventory]
  const title = useRowTitles(pool)
  const root = pool.find(r => targetKey(r.target) === selected)
  const type =
    root?.target.kind === 'part'
      ? schema.componentTypes?.find(t => t.key === root?.typeKey)
      : schema.gearTypes.find(t => t.key === root?.typeKey)
  const entries = root ? sources(schema, root, inventory, definitions) : []
  const layout = root ? capturedLayout(schema, root, entries) : []
  const problem = !root
    ? t('workshop.costs.problems.subject')
    : hasConflictingDefaults(schema, layout, entries, choices)
      ? t('workshop.catalog.conflictingPositionDefaults')
      : undefined
  const units = useUnitFormatters()
  const context: FactContext = { schema, language, t, units }
  const rules = root ? (definitions?.(root) ?? defaultsFor(schema, root)).tasks : undefined
  return (
    <div className="space-y-4">
      <h3 className="text-lg font-semibold">{t('workshop.catalog.fromInventory')}</h3>
      <SelectField
        label={t('workshop.catalog.captureSource')}
        value={selected}
        onChange={selected => onDraft({ selected, choices: {} })}
      >
        <option value="" disabled>
          {t('workshop.editor.choose')}
        </option>
        {pool.map(row => (
          <option key={targetKey(row.target)} value={targetKey(row.target)}>
            {title(row)}
          </option>
        ))}
      </SelectField>
      {root && (
        <>
          {type && !isRemovedType(type) && !!root.identity?.freeFields?.length && (
            <Section title={t('workshop.catalog.promote', { type: label(type) })}>
              {root.identity.freeFields.map(f => (
                <div key={f.key} className="flex flex-wrap items-center justify-between gap-2">
                  <span>{[f.label, withUnit(display(f.value), f.unit, t)].filter(Boolean).join(' · ')}</span>
                  <button type="button" className={secondaryClass} onClick={() => onPromote(root, f)}>
                    {t('workshop.catalog.promoteField', { name: f.label })}
                  </button>
                </div>
              ))}
            </Section>
          )}
          <p className={mutedClass}>{t('workshop.catalog.copyHelp')}</p>
          {!!rules?.length && (
            <Section title={t('workshop.catalog.tasks')}>
              <Values
                options={rules.map(a => ({
                  key: a.key,
                  name: [local(a.labels), taskRule(a, context)].join(' · '),
                }))}
                value={choices[selected]?.tasks}
                onChange={tasks => setChoices({ ...choices, [selected]: { tasks } })}
              />
            </Section>
          )}
          {layout.map(({ row: holder, positions }) => {
            const free = positions.filter(({ rows }) => !rows.length)
            const template = { slots: positions.map(({ slot }) => slot) } as Template
            const name = (slot: Slot) => {
              const facts = positionFacts(template, slot, context)
              return [facts.name, facts.alternatives].filter(Boolean).join(' · ')
            }
            return (
              <section key={targetKey(holder.target)} className="min-w-0">
                <h4 className="mb-1 font-semibold">{rowTitle(holder)}</h4>
                {positions.flatMap(({ slot, rows }) =>
                  rows.map(row => (
                    <CapturedPart
                      key={targetKey(row.target)}
                      title={[
                        name(slot),
                        rowTitle(row),
                        rows.length > 1 && bikePositionLabel(row.at.bikePosition, language),
                      ]
                        .filter(Boolean)
                        .join(': ')}
                      source={entries.find(entry => entry.row === row)}
                      slot={slot}
                      choice={choices[targetKey(row.target)]}
                      context={context}
                      onChoice={choice => setChoices({ ...choices, [targetKey(row.target)]: choice })}
                    />
                  )),
                )}
                {free.length > 0 && (
                  <p className={'border-t border-neutral-200 py-3 dark:border-neutral-700 ' + mutedClass}>
                    {t('workshop.catalog.freePositions', { positions: free.map(({ slot }) => name(slot)).join(', ') })}
                  </p>
                )}
              </section>
            )
          })}
        </>
      )}
      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-neutral-200 pt-4 dark:border-neutral-700">
        <button type="button" className={linkButtonClass} onClick={onCancel}>
          <ChevronLeft className="size-4" aria-hidden />
          {t('common.cancel')}
        </button>
        <PrimaryAction
          problem={problem}
          label={t('workshop.catalog.createTemplate')}
          onAction={() => root && !problem && onCreate(fromInventory(schema, root, entries, choices, rules))}
        />
      </div>
    </div>
  )
}

/** A mounted part of the new template: its position and the details and rules to copy. */
function CapturedPart({
  title,
  source,
  slot,
  choice = {},
  context,
  onChoice,
}: {
  title: string
  source?: Source
  slot: Slot
  choice?: ImportOptions
  context: FactContext
  onChoice: (choice: ImportOptions) => void
}) {
  const { t, language, label, local } = useLabels()
  if (!source) return null
  const { row, fields, defaults } = source
  const unique = <T extends { key: string }>(items: readonly T[]) => [...new Map(items.map(i => [i.key, i])).values()]
  const tasks = unique([...(slot.tasks ?? []), ...(defaults.tasks ?? [])])
  const measurements = unique([...(slot.measurements ?? []), ...(defaults.measurements ?? [])])
  if (!tasks.length && !measurements.length && !fields.length)
    return <p className="border-t border-neutral-200 py-3 pl-6 dark:border-neutral-700">{title}</p>
  const display = (field: Attribute) =>
    fieldValueText(row.attributes?.[field.key], field, key => optionSetOptions(context.schema, key), t, language)
  return (
    <Section title={title}>
      {!!fields.length && (
        <fieldset>
          <legend>{t('workshop.editor.technical')}</legend>
          <Values
            options={fields.map(a => ({ key: a.key, name: [label(a), display(a)].join(' · ') }))}
            value={choice.fields}
            onChange={fields => onChoice({ ...choice, fields })}
          />
        </fieldset>
      )}
      {!!tasks.length && (
        <fieldset>
          <legend>{t('workshop.catalog.tasks')}</legend>
          <Values
            options={tasks.map(a => ({ key: a.key, name: [local(a.labels), taskRule(a, context)].join(' · ') }))}
            value={chosenRules('tasks', slot, choice)}
            onChange={tasks => onChoice({ ...choice, tasks })}
          />
        </fieldset>
      )}
      {!!measurements.length && (
        <fieldset>
          <legend>{t('workshop.catalog.measurements')}</legend>
          <Values
            options={measurements.map(a => ({ key: a.key, name: local(a.labels) }))}
            value={chosenRules('measurements', slot, choice)}
            onChange={measurements => onChoice({ ...choice, measurements })}
          />
        </fieldset>
      )}
    </Section>
  )
}
