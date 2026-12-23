import { useId, useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import type { Gear, GearStatus } from '@/api/types'
import type { WorkshopLink } from '@/api/workshop'
import GearForm from '@/components/GearForm'
import GearGeometryTab from '@/components/gear/GearGeometryTab'
import GearSportsTab from '@/components/gear/GearSportsTab'
import { deepEqual } from '@/lib/deepEqual'
import { useGearSchema } from '@/lib/gearSchema'
import { gearTypeAppliesToTarget } from '@/lib/gearSchemaHelpers'
import { supportedTimeZones } from '@/lib/taskSchedule'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { partStatusLabels } from '../partPresentation'
import { FormActions, secondaryClass, fieldClass, inputClass, mutedClass } from '../controls'
import { EquipmentOpeningFields, openingValues, type OpeningDraft } from './EquipmentOpeningFields'
import { type Assembly, EquipmentStart } from './EquipmentStart'
import { type EquipmentFocus, equipmentStart } from './typeStart'
import { metricInput } from '@/lib/gearUsageMetrics'
import {
  effectiveEquipment,
  equipmentCreateChanges,
  equipmentEditChanges,
  equipmentGeometryChanges,
  equipmentGeometryItem,
  equipmentOpeningChanges,
  equipmentSportsChanges,
  equipmentStatusChanges,
  equipmentZoneChanges,
  geometryBindings,
  supportsEquipmentIdentity,
} from './equipmentModel'
import { EquipmentError, type EquipmentEditorProps, type EquipmentFollowUp } from './equipmentTypes'
import { IdentityCodeFields, LinksEditor } from '../IdentityExtras'
import { identityCodeKeys, identityCodesFor } from '../identityCodes'
import { WorkshopDialog } from '../WorkshopDialog'
import { withRecorded } from '../editor/catalog'

const states = ['active', 'stored', 'retired'] as const

/** Shows an error above the form when it appears, wherever the form is scrolled to. */
const reveal = (element: HTMLElement | null) => element?.scrollIntoView?.({ block: 'nearest' })

export function EquipmentEditor(props: EquipmentEditorProps) {
  return (
    <EquipmentEditorDialog
      key={JSON.stringify([props.intent, props.row?.target.id ?? props.gear?.id, props.status])}
      {...props}
    />
  )
}

function EquipmentEditorDialog({
  intent,
  gear,
  row,
  categoryScope,
  status,
  draft,
  at,
  anchor,
  beforeId,
  zone,
  equipment,
  mounted,
  renderTime,
  onReview,
  onClose,
  onClassify,
}: EquipmentEditorProps) {
  const { t } = useTranslation()
  const units = useUnitFormatters().options.units
  const mountedChoice = useId()
  const schema = useGearSchema()
  const evidence = { gear, row }
  const item = effectiveEquipment(evidence)
  const time = { at: at ?? '', anchor, beforeId }
  const newEquipment = intent === 'create'
  const [error, setError] = useState<EquipmentError>()
  const [openings, setOpenings] = useState<OpeningDraft>({})
  // The limit of each kind and the chosen way to the parts stay while the type is still being decided.
  const [limits, setLimits] = useState<Partial<Record<EquipmentFocus['key'], string>>>({})
  const [assembly, setAssembly] = useState<Assembly>(newEquipment && draft?.componentEdits?.length ? 'parts' : '')
  const [nextStatus, setNextStatus] = useState<GearStatus>(status ?? item?.status ?? 'active')
  const [store, setStore] = useState(false)
  const [nextZone, setNextZone] = useState(zone ?? 'UTC')
  const [geometry, setGeometry] = useState<Record<string, unknown>>({})
  // Codes and links are kept here: the shared gear form knows neither.
  const [codes, setCodes] = useState<Record<string, unknown>>(() =>
    Object.fromEntries(
      identityCodeKeys.flatMap(key => (item?.attributes?.[key] == null ? [] : [[key, item.attributes[key]]])),
    ),
  )
  const [links, setLinks] = useState<WorkshopLink[]>(() => row?.identity?.links ?? row?.links ?? [])
  const leftOn = nextStatus === 'retired' ? (mounted?.parts ?? []) : []
  const values = openingValues(openings, units)
  const identityEditor = intent === 'edit' || intent === 'sports' || intent === 'geometry'
  const requiresClassification = identityEditor && !supportsEquipmentIdentity(evidence)
  const rawType = item && !schema.gearTypes.some(type => type.key === item.type) ? item.type : undefined
  const geometryItem = item && equipmentGeometryItem(item, schema)
  // The original form also edited the parts of existing equipment; here they are changed one by one.
  const draftParts = newEquipment
    ? []
    : (draft?.componentEdits ?? []).filter(
        part =>
          !deepEqual(
            part,
            gear?.components?.find(known => known.id === part.id),
          ),
      )

  function submit(action: () => void) {
    setError(undefined)
    try {
      action()
    } catch (failure) {
      if (failure instanceof EquipmentError) setError(failure)
      else throw failure
    }
  }

  // Consumables are traded items with numbers; other equipment has a model year.
  const codeKind = (type: string) =>
    schema.gearTypes.find(gearType => gearType.key === type)?.defaultAssignmentRoleKey === 'consumable'
      ? 'consumable'
      : 'equipment'

  /** The chosen way to the parts, as far as the type offers it. */
  function assemblyFor({ templates, partsList }: ReturnType<typeof equipmentStart>): Assembly {
    if (assembly === 'parts') return partsList ? assembly : ''
    if (assembly === 'capture') return templates.length || partsList ? assembly : ''
    return templates.some(template => assembly === `template:${template.key}`) ? assembly : ''
  }

  function startOptions(type: string) {
    const start = equipmentStart(schema, type)
    const way = assemblyFor(start)
    const followUp: EquipmentFollowUp | undefined =
      way === 'capture'
        ? { kind: 'capture' }
        : way.startsWith('template:')
          ? { kind: 'template', key: way.slice('template:'.length) }
          : undefined
    const limit = start.focus && limits[start.focus.key]?.trim()
    return {
      followUp,
      task:
        start.focus && limit
          ? {
              ...start.focus.task,
              name: t(`workshop.equipment.start.${start.focus.key}.task`),
              limit: metricInput(start.focus.task.metric, units).value(limit),
              zone: zone ?? 'UTC',
            }
          : undefined,
    }
  }

  function saveMetadata(form: Partial<Gear>) {
    // The codes shown for the type replace the stored ones; others stay as they are.
    const shown: readonly string[] = identityCodesFor(codeKind(form.type ?? item?.type ?? ''))
    const base = form.attributes ?? item?.attributes ?? {}
    const attributes = Object.fromEntries(Object.entries(base).filter(([key]) => !shown.includes(key)))
    const entered = Object.fromEntries(Object.entries(codes).filter(([key]) => shown.includes(key)))
    const patch = { ...form, attributes: { ...attributes, ...entered }, links }
    submit(() => {
      if (newEquipment) {
        const result = equipmentCreateChanges(patch, values, time, schema, startOptions(patch.type ?? ''))
        onReview(result.changes, result.context)
      } else onReview(equipmentEditChanges(evidence, patch, time, schema))
    })
  }

  function actions(problem?: string) {
    return (
      <FormActions
        problem={problem ?? (at ? undefined : t('workshop.equipment.errors.invalidTime'))}
        onClose={onClose}
      />
    )
  }

  function submitForm(event: FormEvent<HTMLFormElement>, action: () => void) {
    event.preventDefault()
    submit(action)
  }

  return (
    <WorkshopDialog
      title={t(`workshop.equipment.titles.${intent}`)}
      maxWidth="max-w-3xl"
      edited={!!draft}
      onClose={onClose}
    >
      {!newEquipment && intent !== 'zone' && item && <p className={mutedClass}>{item.name}</p>}
      {requiresClassification ? (
        <div className="space-y-2">
          <p>{t('workshop.equipment.errors.classification')}</p>
          {onClassify && (
            <button type="button" className={secondaryClass} onClick={onClassify}>
              {t('workshop.equipment.classify')}
            </button>
          )}
          <button type="button" className={secondaryClass} onClick={onClose}>
            {t('common.cancel')}
          </button>
        </div>
      ) : !item && !newEquipment && intent !== 'zone' ? (
        <p role="alert">{t('workshop.equipment.errors.missingEquipment')}</p>
      ) : (
        <>
          {/* The zone counts for the whole history, whenever it is changed. */}
          {!newEquipment && intent !== 'zone' && renderTime?.()}
          {rawType && identityEditor && (
            <p className="text-sm text-neutral-600 dark:text-neutral-400">
              {t('workshop.equipment.rawType', { type: rawType })}
            </p>
          )}
          {error && (
            <p
              role="alert"
              ref={reveal}
              className="rounded-lg border border-rose-500/60 px-3 py-2 text-sm text-rose-700 dark:text-rose-300"
            >
              {t(`workshop.equipment.errors.${error.code}`, { detail: error.detail })}
            </p>
          )}
          {draftParts.length > 0 && (
            <p role="status" className="text-sm text-neutral-600 dark:text-neutral-400">
              {t('workshop.detail.held.parts', { names: draftParts.map(part => part.name).join(', ') })}
            </p>
          )}
          {(newEquipment || intent === 'edit') && (
            <GearForm
              gear={newEquipment ? undefined : item}
              draft={draft}
              catalogFor={(schema, typeKey) =>
                withRecorded(schema, row, { typeKey, templateKey: row?.identity?.templateKey })
              }
              categoryScope={categoryScope}
              showComponents={type => newEquipment && assemblyFor(equipmentStart(schema, type)) === 'parts'}
              renderStart={type => {
                const start = equipmentStart(schema, type)
                const focus = start.focus?.key
                return (
                  newEquipment && (
                    <EquipmentStart
                      start={start}
                      canCapture={
                        !!equipment?.some(row =>
                          start.templates.some(
                            template =>
                              template.gearType && gearTypeAppliesToTarget(schema, template.gearType, row.typeKey),
                          ),
                        )
                      }
                      openings={openings}
                      onOpenings={setOpenings}
                      limit={(focus && limits[focus]) ?? ''}
                      onLimit={value => focus && setLimits({ ...limits, [focus]: value })}
                      assembly={assemblyFor(start)}
                      onAssembly={setAssembly}
                    />
                  )
                )
              }}
              onSave={saveMetadata}
              submitLabel={t('workshop.editor.review')}
              onCancel={onClose}
              renderExtras={type => (
                <div className="space-y-4 text-sm">
                  {newEquipment && (
                    <>
                      <details className="space-y-3 border-t border-neutral-200 pt-3 dark:border-neutral-800">
                        <summary className="cursor-pointer rounded text-sm font-medium focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
                          {t('workshop.equipment.opening.title')}
                        </summary>
                        <EquipmentOpeningFields
                          draft={openings}
                          onChange={setOpenings}
                          titled
                          omit={equipmentStart(schema, type).focus?.usage}
                        />
                      </details>
                      {renderTime?.()}
                    </>
                  )}
                  {/* Inline rather than folded away: the browser cannot point at an invalid field in a closed section. */}
                  <div className="grid gap-3 sm:grid-cols-2">
                    <IdentityCodeFields
                      keys={identityCodesFor(codeKind(type))}
                      attributes={codes}
                      onChange={setCodes}
                      inputClass={inputClass}
                    />
                  </div>
                  <LinksEditor links={links} onChange={setLinks} inputClass={inputClass} />
                </div>
              )}
            />
          )}
          {intent === 'sports' && item && !rawType && (
            <GearSportsTab
              item={item}
              gearType={item.type}
              submitLabel={t('workshop.editor.review')}
              onSave={predicates => submit(() => onReview(equipmentSportsChanges(evidence, predicates, time, schema)))}
            />
          )}
          {intent === 'geometry' &&
            geometryItem &&
            !rawType &&
            (geometryBindings(geometryItem.type, schema).length ? (
              <form
                className="space-y-4"
                onSubmit={event =>
                  submitForm(event, () => onReview(equipmentGeometryChanges(evidence, geometry, time, schema)))
                }
              >
                <GearGeometryTab
                  item={{ ...geometryItem, attributes: { ...geometryItem.attributes, ...geometry } }}
                  schema={schema}
                  onChange={patch => setGeometry(current => ({ ...current, ...patch }))}
                />
                {actions(Object.keys(geometry).length ? undefined : t('workshop.editor.errors.unchanged'))}
              </form>
            ) : (
              <p>{t('workshop.equipment.noGeometry')}</p>
            ))}
          {intent === 'status' && item && (
            <form
              className="space-y-4"
              onSubmit={event =>
                submitForm(event, () =>
                  onReview(equipmentStatusChanges(evidence, nextStatus, time, store ? leftOn : [])),
                )
              }
            >
              <label className={fieldClass}>
                {t('workshop.equipment.status.label')}
                <select
                  className={inputClass}
                  value={nextStatus}
                  onChange={event => setNextStatus(event.target.value as GearStatus)}
                >
                  {states.map(state => (
                    <option key={state} value={state}>
                      {t(partStatusLabels[state])}
                    </option>
                  ))}
                </select>
              </label>
              {leftOn.length > 0 && (
                <fieldset className="space-y-1.5 text-sm">
                  <legend className="mb-1 font-medium">
                    {t('workshop.equipment.status.mounted', { count: leftOn.length })}
                  </legend>
                  {[false, true].map(choice => (
                    <label key={String(choice)} className="flex cursor-pointer items-start gap-2">
                      <input
                        type="radio"
                        name={mountedChoice}
                        className="mt-0.5 accent-accent-DEFAULT"
                        checked={store === choice}
                        onChange={() => setStore(choice)}
                      />
                      <span>
                        {t(`workshop.equipment.status.${choice ? 'store' : 'keep'}`)}
                        {choice && (
                          <span className={`block ${mutedClass}`}>{t('workshop.equipment.status.storeHelp')}</span>
                        )}
                      </span>
                    </label>
                  ))}
                </fieldset>
              )}
              {actions(nextStatus === 'retired' && mounted?.pending ? t('workshop.editor.errors.loading') : undefined)}
            </form>
          )}
          {intent === 'opening' && (
            <form
              className="space-y-4"
              onSubmit={event => submitForm(event, () => onReview(equipmentOpeningChanges(evidence, values, time)))}
            >
              <EquipmentOpeningFields row={row} zone={zone} draft={openings} onChange={setOpenings} />
              {actions(values.length ? undefined : t('workshop.equipment.errors.noValues'))}
            </form>
          )}
          {intent === 'zone' && (
            <form
              className="space-y-4"
              onSubmit={event => submitForm(event, () => onReview(equipmentZoneChanges(nextZone, time)))}
            >
              <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('workshop.equipment.zone.help')}</p>
              <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('workshop.equipment.zone.effect')}</p>
              <label className={`${fieldClass} max-w-sm`}>
                {t('workshop.equipment.zone.label')}
                <select className={inputClass} value={nextZone} onChange={event => setNextZone(event.target.value)}>
                  {supportedTimeZones(zone).map(name => (
                    <option key={name} value={name}>
                      {name}
                    </option>
                  ))}
                </select>
              </label>
              {actions(nextZone === zone ? t('workshop.equipment.errors.sameZone') : undefined)}
            </form>
          )}
        </>
      )}
    </WorkshopDialog>
  )
}
