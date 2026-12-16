import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import type { Device } from '@/api/hardware'
import { fetchSegments, type Segment } from '@/api/segments'
import { displayTagName } from '@/lib/i18nDisplay'
import { sameId } from '@/lib/ruleSchedules'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useInfiniteQuery } from '@tanstack/react-query'
import { X } from 'lucide-react'
import type { AutomationRule, RuleConditionGroup, RuleCondition, Gear } from '@/api/types'
import {
  formatDistanceCompact as formatUnitDistanceCompact,
  formatElevation as formatUnitElevation,
  type UnitFormatOptions,
} from '@/lib/units'
import { useCurrentUserId } from '@/providers/UserProvider'
import {
  currentLanguage,
  inputClass,
  findFieldDef,
  categoriesForTrigger,
  conditionCategoryLabel,
  conditionFieldLabel,
  defaultValueForField,
  operatorLabel,
  optionLabel,
  RULE_TRAIT_CONDITION_FIELD_KEYS,
  type ConditionField,
} from './catalog'
import {
  canonicalUuid,
  changeOperator,
  defaultCondition,
  resolveTagSelection,
  unavailableTag,
  type RuleTag,
} from './normalize'
import { sportTupleControlFields } from './sport'
import { SportTupleListConditionControl } from './SportControl'
import { UnifiedGeofenceEditor } from './Geofence'
import { displayRangePart, storedRangePart, displayNumberValue, storedNumberValue, unitLabel } from './units'
const SEGMENT_PREVIEW_TYPES = new Set(['standard', 'trail', 'lap', 'lift', 'wintersport', 'wassersport'])
const SEGMENT_PREVIEW_SPORT_GROUPS = new Set(['bike', 'foot', 'swim', 'ski', 'paddle', 'generic'])
const SEGMENT_PREVIEW_VISIBILITY = new Set(['public', 'private', 'shared'])

function formatSegmentDistance(m: number | undefined, unitOptions: UnitFormatOptions): string | null {
  if (m == null) return null
  return formatUnitDistanceCompact(m, unitOptions)
}

function segmentPreview(segment: Segment, t: TFunction, unitOptions: UnitFormatOptions): string {
  return [
    SEGMENT_PREVIEW_TYPES.has(segment.segment_type)
      ? t(`ruleEditor.segmentPreview.types.${segment.segment_type}`)
      : t('ruleEditor.segmentPreview.types.unknown'),
    SEGMENT_PREVIEW_SPORT_GROUPS.has(segment.sport_group)
      ? t(`ruleEditor.segmentPreview.sportGroups.${segment.sport_group}`)
      : t('ruleEditor.segmentPreview.sportGroups.unknown'),
    formatSegmentDistance(segment.distance_m, unitOptions),
    segment.elevation_gain_m != null ? formatUnitElevation(segment.elevation_gain_m, unitOptions) : null,
    SEGMENT_PREVIEW_VISIBILITY.has(segment.visibility)
      ? t(`ruleEditor.segmentPreview.visibility.${segment.visibility}`)
      : t('ruleEditor.segmentPreview.visibility.unknown'),
  ]
    .filter(Boolean)
    .join(' · ')
}

function ConditionValueEditor({
  trigger,
  fieldDef,
  cond,
  onChange,
  tagSelection,
  gearList,
  recorders,
  sensors,
}: {
  trigger: AutomationRule['trigger_event']
  fieldDef: ConditionField
  cond: RuleCondition
  onChange: (patch: Partial<RuleCondition>) => void
  tagSelection?: ReturnType<typeof resolveTagSelection>
  gearList: Gear[]
  recorders?: Device[]
  sensors?: Device[]
}) {
  const { t, i18n } = useTranslation()
  const language = currentLanguage(i18n.language)
  const unitFormatters = useUnitFormatters()
  const { inputType } = fieldDef

  const userId = useCurrentUserId()
  const segmentQuery = useInfiniteQuery({
    queryKey: ['rule-editor-segments', userId],
    queryFn: ({ pageParam }) => fetchSegments({ limit: 100, cursor: pageParam }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: page => (page.has_more ? page.next_cursor : undefined),
    enabled: inputType === 'segment',
    staleTime: 60000,
  })
  const segmentOptions = segmentQuery.data?.pages.flatMap(page => page.segments ?? []) ?? []
  const kind = fieldDef.valueTypes[cond.op]
  const threshold = kind === 'rank' ? 'rank' : kind === 'time' ? 'time_s' : null
  const segmentId = typeof cond.value === 'string' ? cond.value : (cond.value?.segment_id ?? '')
  const selectedSegment = segmentOptions.find(segment => segment.id === segmentId)
  // Resolve dynamic options for device fields
  function deviceOption(d: Device) {
    return { value: d.id, label: d.custom_name || d.product_name || d.manufacturer || d.id }
  }
  function gearOptions() {
    const options = gearList
      .filter(gear => !gear.is_retired && gear.status !== 'retired')
      .map(gear => ({ value: gear.id, label: gear.name || gear.id }))
    const known = new Set(options.map(option => option.value))
    const selected = Array.isArray(cond.value) ? cond.value : cond.value ? [cond.value] : []
    for (const value of selected) {
      const id = String(value)
      if (!id || known.has(id)) continue
      options.push({ value: id, label: t('ruleEditor.conditionControls.unlistedGear', { id }) })
      known.add(id)
    }
    return options
  }
  const resolvedFieldDef: ConditionField = (() => {
    if (tagSelection && kind === 'list') {
      return {
        ...fieldDef,
        options: tagSelection.validTags
          .filter(tag => !unavailableTag(tag, trigger) || tagSelection.values.some(id => sameId(tag.id, id)))
          .map(tag => ({ value: canonicalUuid(tag.id), label: displayTagName(tag, t) })),
      }
    }
    if (fieldDef.field === 'gear_id') {
      return { ...fieldDef, options: gearOptions() }
    }
    if (fieldDef.field === 'recording_device_id' && recorders) {
      return { ...fieldDef, options: recorders.map(deviceOption) }
    }
    if (fieldDef.field === 'sensor_device_ids' && sensors) {
      return { ...fieldDef, options: sensors.map(deviceOption) }
    }
    return fieldDef
  })()
  const effectiveOptions = resolvedFieldDef.options ?? fieldDef.options

  if (inputType === 'sportTupleList') {
    return (
      <div className="flex-1 min-w-0">
        <SportTupleListConditionControl
          conditions={[cond]}
          onChange={conditions => {
            const sportTuple = conditions.find(condition => condition.field === 'sport_tuple')
            onChange({ field: 'sport_tuple', op: sportTuple?.op ?? cond.op, value: sportTuple?.value ?? [] })
          }}
          onRemove={() => onChange({ value: [] })}
        />
      </div>
    )
  }

  if (inputType === 'bool') {
    return (
      <select
        value={typeof cond.value === 'boolean' ? String(cond.value) : ''}
        onChange={e => onChange({ value: e.target.value === '' ? undefined : e.target.value === 'true' })}
        className={inputClass + ' flex-1 min-w-0'}
      >
        <option value="">{t('ruleEditor.conditionControls.choose')}</option>
        <option value="true">{t('ruleEditor.choices.yes')}</option>
        <option value="false">{t('ruleEditor.choices.no')}</option>
      </select>
    )
  }

  if (
    (inputType === 'tag' && kind === 'list') ||
    inputType === 'enum' ||
    (cond.field === 'weather_condition' && ['eq', 'neq'].includes(cond.op))
  ) {
    const selected: string[] = tagSelection
      ? tagSelection.values.map(canonicalUuid)
      : Array.isArray(cond.value)
        ? cond.value.map(String)
        : cond.value != null && cond.value !== ''
          ? [String(cond.value)]
          : []
    const unknown = selected.filter(v => !effectiveOptions.some(option => option.value === v))
    if (kind === 'list') {
      function toggle(v: string) {
        if (
          RULE_TRAIT_CONDITION_FIELD_KEYS.has(cond.field) &&
          !unknown.includes(v) &&
          selected.includes(v) &&
          selected.length === 1
        ) {
          return
        }
        onChange({ value: selected.includes(v) ? selected.filter(x => x !== v) : [...selected, v] })
      }
      return (
        <div className="flex flex-wrap gap-1 flex-1 min-w-0">
          {unknown.map(value => (
            <button
              type="button"
              className="break-all text-sm text-amber-700 dark:text-amber-300 underline"
              key={value}
              onClick={() => toggle(value)}
            >
              {t('ruleEditor.removeUnlisted', { value })}
            </button>
          ))}
          {!effectiveOptions.length && !unknown.length && <p className="text-xs">{t('ruleEditor.noChoices')}</p>}
          {effectiveOptions.map(s => (
            <button
              key={s.value}
              aria-pressed={selected.includes(s.value)}
              type="button"
              onClick={() => toggle(s.value)}
              className={`px-2 py-0.5 rounded text-xs font-medium border transition-colors cursor-pointer ${
                selected.includes(s.value)
                  ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
                  : 'border-neutral-300 dark:border-neutral-600 text-neutral-600 dark:text-neutral-400 hover:border-accent-400'
              }`}
            >
              {optionLabel(cond.field, s, t, language)}
            </button>
          ))}
        </div>
      )
    }
    return (
      <select
        value={String(cond.value ?? '')}
        onChange={e => onChange({ value: e.target.value })}
        className={inputClass + ' flex-1 min-w-0'}
      >
        <option value="">{t('ruleEditor.conditionControls.choose')}</option>

        {unknown.map(value => (
          <option key={value} value={value}>
            {t('ruleEditor.unlisted', { value })}
          </option>
        ))}
        {effectiveOptions.map(s => (
          <option key={s.value} value={s.value}>
            {optionLabel(cond.field, s, t, language)}
          </option>
        ))}
      </select>
    )
  }

  if (inputType === 'number' && cond.op === 'between') {
    const parts = typeof cond.value === 'string' ? cond.value.split(',') : ['', '']
    const from = displayRangePart(fieldDef, parts[0] ?? '', unitFormatters.options)
    const to = displayRangePart(fieldDef, parts[1] ?? '', unitFormatters.options)
    const displayUnit = unitLabel(fieldDef.unit, unitFormatters.options)
    return (
      <div className="flex items-center gap-2 flex-1 min-w-0">
        <input
          type="number"
          step="any"
          placeholder={t('ruleEditor.conditionControls.from')}
          value={from}
          onChange={e =>
            onChange({
              value: `${storedRangePart(fieldDef, e.target.value, unitFormatters.options)},${parts[1] ?? ''}`,
            })
          }
          className={inputClass + ' w-24'}
        />
        <span className="text-neutral-500 text-xs">–</span>
        <input
          type="number"
          step="any"
          placeholder={t('ruleEditor.conditionControls.to')}
          value={to}
          onChange={e =>
            onChange({
              value: `${parts[0] ?? ''},${storedRangePart(fieldDef, e.target.value, unitFormatters.options)}`,
            })
          }
          className={inputClass + ' w-24'}
        />
        {displayUnit && <span className="text-xs text-neutral-400">{displayUnit}</span>}
      </div>
    )
  }

  if (inputType === 'number') {
    const displayUnit = unitLabel(fieldDef.unit, unitFormatters.options)
    return (
      <div className="flex items-center gap-1 flex-1 min-w-0">
        <input
          type="number"
          step="any"
          value={displayNumberValue(fieldDef, cond.value, unitFormatters.options)}
          onChange={e => onChange({ value: storedNumberValue(fieldDef, e.target.value, unitFormatters.options) })}
          placeholder={t('ruleEditor.conditionControls.valuePlaceholder')}
          className={inputClass + ' flex-1 min-w-0'}
        />
        {displayUnit && <span className="text-xs text-neutral-400">{displayUnit}</span>}
      </div>
    )
  }

  if (tagSelection) {
    const { validTags, rawValue, matchedTag, missing, selectValue } = tagSelection
    return (
      <select
        aria-invalid={missing || undefined}
        value={selectValue}
        onChange={e => onChange({ value: canonicalUuid(e.target.value) })}
        className={`${inputClass} flex-1 min-w-0 ${missing ? 'border-amber-400 dark:border-amber-600' : ''}`}
      >
        <option value="">{t('ruleEditor.conditionControls.chooseTag')}</option>

        {rawValue && !matchedTag && (
          <option value={selectValue}>{t('ruleEditor.unlisted', { value: selectValue })}</option>
        )}
        {validTags
          .filter(tag => !unavailableTag(tag, trigger) || sameId(tag.id, rawValue))
          .map(tag => (
            <option key={tag.id} value={canonicalUuid(tag.id)} disabled={unavailableTag(tag, trigger)}>
              {displayTagName(tag, t)}
            </option>
          ))}
      </select>
    )
  }

  if (inputType === 'segment') {
    return (
      <div className="flex-1 min-w-0 space-y-1">
        <select
          aria-label={t('ruleEditor.conditionControls.chooseSegment')}
          value={segmentId}
          onChange={e =>
            onChange({
              value: threshold ? { segment_id: e.target.value, [threshold]: cond.value?.[threshold] } : e.target.value,
            })
          }
          className={inputClass + ' w-full min-w-0'}
        >
          <option value="">{t('ruleEditor.conditionControls.chooseSegmentWithDots')}</option>
          {segmentOptions.map(segment => (
            <option key={segment.id} value={segment.id}>
              {segment.name}
            </option>
          ))}
          {segmentId && !selectedSegment && (
            <option value={segmentId}>{t('ruleEditor.conditionControls.unlistedSegment', { id: segmentId })}</option>
          )}
        </select>

        {segmentQuery.hasNextPage && (
          <button
            type="button"
            className="text-xs text-accent-DEFAULT"
            disabled={segmentQuery.isFetchingNextPage}
            onClick={() => segmentQuery.fetchNextPage()}
          >
            {t('ruleEditor.moreSegments')}
          </button>
        )}
        {threshold && (
          <label className="flex items-center gap-2 text-sm">
            {t(`ruleEditor.${threshold}`)}
            <input
              type="number"
              className={inputClass + ' w-24'}
              min={1}
              value={cond.value?.[threshold] ?? ''}
              onChange={event =>
                onChange({
                  value: {
                    segment_id: segmentId,
                    [threshold]: event.target.value ? Number(event.target.value) : undefined,
                  },
                })
              }
            />
          </label>
        )}
        {selectedSegment && (
          <p className="text-[11px] text-neutral-500 dark:text-neutral-400">
            {segmentPreview(selectedSegment, t, unitFormatters.options)}
          </p>
        )}
      </div>
    )
  }

  if (inputType === 'geofence') {
    return (
      <div className="flex-1 min-w-0 w-full">
        <UnifiedGeofenceEditor value={cond.value} onChange={v => onChange({ value: v })} />
      </div>
    )
  }

  // Default: free text
  return (
    <input
      type="text"
      value={cond.value ?? ''}
      onChange={e => onChange({ value: e.target.value })}
      placeholder={t('ruleEditor.conditionControls.valuePlaceholder')}
      className={inputClass + ' flex-1 min-w-0'}
    />
  )
}

function ConditionRow({
  trigger,
  cond,
  onUpdate,
  onRemove,
  tags,
  tagsLoaded,
  gearList,
  recorders,
  sensors,
}: {
  trigger: AutomationRule['trigger_event']
  cond: RuleCondition
  onUpdate: (patch: Partial<RuleCondition>) => void
  onRemove: () => void
  tags: RuleTag[]
  tagsLoaded?: boolean
  gearList: Gear[]
  recorders?: Device[]
  sensors?: Device[]
}) {
  const { t, i18n } = useTranslation()
  const language = currentLanguage(i18n.language)
  const categories = categoriesForTrigger(trigger)
  const current = findFieldDef(cond.field)
  const tagSelection = current?.inputType === 'tag' ? resolveTagSelection(tags, cond.value, tagsLoaded) : undefined
  const category = categories.find(c => c.key === current?.category)
  const allowed = current?.triggers.includes(trigger)
  const shape = current?.valueTypes[cond.op]
  const conflict = !allowed || !shape
  function selectField(field?: ConditionField) {
    if (field) onUpdate({ field: field.field, op: field.operators[0], value: defaultValueForField(field) })
  }
  return (
    <div className="space-y-1">
      <div className="flex items-center gap-2 flex-wrap">
        <select
          value={category?.key ?? ''}
          className={inputClass}
          onChange={event => selectField(categories.find(c => c.key === event.target.value)?.fields[0])}
        >
          {!category && (
            <option value="" disabled>
              {current ? conditionFieldLabel(current, t, language) : t('ruleEditor.unlisted', { value: cond.field })}
            </option>
          )}
          {categories.map(cat => (
            <option key={cat.key} value={cat.key}>
              {conditionCategoryLabel(cat, t)}
            </option>
          ))}
        </select>
        {category && (category.fields.length > 1 || !allowed) && (
          <select
            className={inputClass}
            value={cond.field}
            onChange={event => selectField(findFieldDef(event.target.value))}
          >
            {!allowed && current && (
              <option value={cond.field} disabled>
                {conditionFieldLabel(current, t, language)}
              </option>
            )}
            {category.fields.map(field => (
              <option key={field.field} value={field.field}>
                {field.field === 'tss' && trigger === 'on_import'
                  ? t('ruleEditor.deviceTSS')
                  : conditionFieldLabel(field, t, language)}
              </option>
            ))}
          </select>
        )}
        {current && current.inputType !== 'sportTupleList' && (current.operators.length > 1 || !shape) && (
          <select
            value={cond.op}
            className={inputClass}
            onChange={event =>
              onUpdate({
                ...changeOperator(cond, event.target.value),
                ...(current.valueTypes[event.target.value] === 'none' ? { value: undefined } : {}),
              })
            }
          >
            {!shape && (
              <option value={cond.op} disabled>
                {t('ruleEditor.unlisted', { value: cond.op })}
              </option>
            )}
            {current.operators.map(op => (
              <option key={op} value={op}>
                {operatorLabel(op, t, cond.field)}
              </option>
            ))}
          </select>
        )}
        {current && shape !== 'none' && current.inputType !== 'geofence' && (
          <ConditionValueEditor
            trigger={trigger}
            fieldDef={current}
            cond={cond}
            onChange={onUpdate}
            tagSelection={tagSelection}
            gearList={gearList}
            recorders={recorders}
            sensors={sensors}
          />
        )}
        <button
          type="button"
          onClick={onRemove}
          title={t('ruleEditor.conditionControls.removeCondition')}
          className="text-neutral-400 hover:text-rose-500 cursor-pointer ml-auto"
        >
          <X size={16} />
        </button>
      </div>
      {current?.inputType === 'geofence' && (
        <UnifiedGeofenceEditor value={cond.value} onChange={value => onUpdate({ value })} />
      )}
      {tagSelection?.validTags.some(
        tag => unavailableTag(tag, trigger) && tagSelection.values.some(id => sameId(tag.id, id)),
      ) && <p className="text-xs text-amber-700 dark:text-amber-300">{t('ruleEditor.weatherTagUnavailable')}</p>}
      {tagSelection?.missing && (
        <p role="alert" className="text-xs text-amber-700 dark:text-amber-300">
          {t('ruleEditor.conditionControls.tagMissingWarning')}
        </p>
      )}
      {conflict && <p className="text-xs text-amber-700 dark:text-amber-300">{t('ruleEditor.incompatible')}</p>}
      {cond.field === 'gear_id' && ['neq', 'not_in'].includes(cond.op) && trigger !== 'on_gear_usage_update' && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('ruleEditor.noGearHint')}</p>
      )}
    </div>
  )
}
export function ConditionGroupBlock({
  trigger,
  group,
  groupIndex,
  totalGroups,
  onChange,
  onRemove,
  tags,
  tagsLoaded,
  gearList,
  recorders,
  sensors,
}: {
  trigger: AutomationRule['trigger_event']
  group: RuleConditionGroup
  groupIndex: number
  totalGroups: number
  onChange: (g: RuleConditionGroup) => void
  onRemove: () => void
  tags: RuleTag[]
  tagsLoaded?: boolean
  gearList: Gear[]
  recorders?: Device[]
  sensors?: Device[]
}) {
  const { t } = useTranslation()
  function addCondition() {
    onChange({ ...group, conditions: [...group.conditions, defaultCondition(trigger)] })
  }
  function removeCondition(i: number) {
    onChange({ ...group, conditions: group.conditions.filter((_, idx) => idx !== i) })
  }
  function updateCondition(i: number, patch: Partial<RuleCondition>) {
    onChange({
      ...group,
      conditions: group.conditions.map((c, idx) => (idx === i ? { ...c, ...patch } : c)),
    })
  }
  const sportTupleFields = sportTupleControlFields(group.conditions, group.logic)
  const hasSportTuple = sportTupleFields.size > 0
  const visibleConditions = group.conditions
    .map((cond, index) => ({ cond, index }))
    .filter(({ cond }) => !(hasSportTuple && sportTupleFields.has(cond.field)))

  return (
    <div className="border border-neutral-200 dark:border-neutral-700 rounded-lg p-3 space-y-2 bg-white dark:bg-neutral-900/30">
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="text-xs text-neutral-500 dark:text-neutral-400 font-medium">
            {t('ruleEditor.conditionControls.groupLabel', { index: groupIndex + 1 })}
          </span>
          {/* AND / OR toggle within this group */}
          <div className="flex rounded overflow-hidden border border-neutral-200 dark:border-neutral-700">
            {(['and', 'or'] as const).map(l => (
              <button
                key={l}
                type="button"
                onClick={() => onChange({ ...group, logic: l })}
                className={`px-2 py-0.5 text-xs font-medium transition-colors cursor-pointer ${
                  group.logic === l
                    ? 'bg-accent-DEFAULT text-white'
                    : 'text-neutral-500 hover:bg-neutral-100 dark:hover:bg-neutral-800'
                }`}
              >
                {l === 'and' ? t('ruleEditor.logic.and') : t('ruleEditor.logic.or')}
              </button>
            ))}
          </div>
          <span className="text-xs text-neutral-400">{t('ruleEditor.conditionControls.withinGroup')}</span>
        </div>
        {totalGroups > 1 && (
          <button
            type="button"
            onClick={onRemove}
            className="text-xs text-neutral-400 hover:text-rose-500 transition-colors cursor-pointer"
            title={t('ruleEditor.conditionControls.removeGroup')}
          >
            {t('ruleEditor.conditionControls.removeGroup')}
          </button>
        )}
      </div>

      <div className="space-y-2">
        {hasSportTuple && (
          <div>
            {trigger === 'on_gear_usage_update' && (
              <p className="text-sm text-amber-700 dark:text-amber-300">{t('ruleEditor.incompatible')}</p>
            )}
            <SportTupleListConditionControl
              conditions={group.conditions}
              onChange={conditions => onChange({ ...group, conditions })}
              onRemove={() =>
                onChange({ ...group, conditions: group.conditions.filter(c => !sportTupleFields.has(c.field)) })
              }
            />
          </div>
        )}
        {visibleConditions.map(({ cond, index }, visibleIndex) => (
          <div key={index}>
            {(hasSportTuple || visibleIndex > 0) && (
              <div className="flex items-center gap-2 my-1">
                <span className="text-xs font-semibold text-accent-DEFAULT uppercase tracking-wide px-1">
                  {group.logic === 'and' ? t('ruleEditor.logic.and') : t('ruleEditor.logic.or')}
                </span>
              </div>
            )}
            <ConditionRow
              trigger={trigger}
              cond={cond}
              onUpdate={patch => updateCondition(index, patch)}
              onRemove={() => removeCondition(index)}
              tags={tags}
              tagsLoaded={tagsLoaded}
              gearList={gearList}
              recorders={recorders}
              sensors={sensors}
            />
          </div>
        ))}
      </div>

      <button
        type="button"
        onClick={addCondition}
        className="text-xs font-medium px-2.5 py-1 rounded border border-accent-DEFAULT/50 text-accent-DEFAULT hover:bg-accent-DEFAULT/10 transition-colors cursor-pointer"
      >
        {t('ruleEditor.conditionControls.addCondition')}
      </button>
    </div>
  )
}
