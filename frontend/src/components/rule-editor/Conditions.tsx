import {
  type UnitFormatOptions,
  formatDistanceCompact as formatUnitDistanceCompact,
  formatElevation as formatUnitElevation,
} from '@/lib/units'
import { type Segment, fetchSegments } from '@/api/segments'
import type { TFunction } from 'i18next'
import {
  RULE_TRAIT_CONDITION_FIELD_KEYS,
  type ConditionField,
  CONDITION_CATEGORIES,
  findFieldDef,
  findCategory,
  opsForField,
  defaultValueForField,
  operatorLabel,
  currentLanguage,
  conditionCategoryLabel,
  conditionFieldLabel,
  optionLabel,
  inputClass,
} from './catalog'
import type { RuleCondition, Gear, RuleConditionGroup } from '@/api/types'
import type { Device } from '@/api/hardware'
import { useTranslation } from 'react-i18next'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useQuery } from '@tanstack/react-query'
import { SportTupleListConditionControl } from './SportControl'
import { displayNumberValue, storedNumberValue, displayRangePart, storedRangePart, unitLabel } from './units'
import { displayTagName } from '@/lib/i18nDisplay'
import { type UnifiedGeofenceValue, UnifiedGeofenceEditor } from './Geofence'
import { defaultCondition } from './normalize'
import { sportTupleControlFields } from './sport'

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

// ---------------------------------------------------------------------------
// Condition value editor — renders the right input for each field type
// ---------------------------------------------------------------------------

function ConditionValueEditor({
  fieldDef,
  cond,
  onChange,
  tags,
  gearList,
  recorders,
  sensors,
}: {
  fieldDef: ConditionField
  cond: RuleCondition
  onChange: (patch: Partial<RuleCondition>) => void
  tags: Array<{ id: string; name: string; color: string }>
  gearList: Gear[]
  recorders?: Device[]
  sensors?: Device[]
}) {
  const { t, i18n } = useTranslation()
  const language = currentLanguage(i18n.language)
  const unitFormatters = useUnitFormatters()
  const { inputType } = fieldDef
  const segmentQuery = useQuery({
    queryKey: ['rule-editor-segments'],
    queryFn: () => fetchSegments({ limit: 100 }),
    enabled: inputType === 'segment',
    staleTime: 60_000,
  })
  const segmentOptions = segmentQuery.data?.segments ?? []
  const selectedSegment = segmentOptions.find(segment => segment.id === String(cond.value ?? ''))

  // Resolve dynamic options for device fields
  function deviceOption(d: Device) {
    return { value: d.id, label: d.custom_name || d.product_name || d.manufacturer || d.id }
  }
  function gearOptions() {
    const options = gearList
      .filter(gear => !gear.is_retired)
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
            onChange({ field: 'sport_tuple', op: 'in', value: sportTuple?.value ?? [] })
          }}
          onRemove={() => onChange({ value: [] })}
        />
      </div>
    )
  }

  if (inputType === 'bool') {
    return (
      <select
        value={String(cond.value ?? 'true')}
        onChange={e => onChange({ value: e.target.value === 'true' })}
        className={inputClass + ' flex-1 min-w-0'}
      >
        <option value="true">{t('ruleEditor.choices.yes')}</option>
        <option value="false">{t('ruleEditor.choices.no')}</option>
      </select>
    )
  }

  if (inputType === 'enum' && effectiveOptions) {
    if (cond.op === 'in' || cond.op === 'contains' || cond.op === 'not_contains') {
      const selected: string[] = Array.isArray(cond.value) ? cond.value : cond.value ? [cond.value] : []
      function toggle(v: string) {
        if (RULE_TRAIT_CONDITION_FIELD_KEYS.has(cond.field) && selected.includes(v) && selected.length === 1) {
          return
        }
        onChange({ value: selected.includes(v) ? selected.filter(x => x !== v) : [...selected, v] })
      }
      return (
        <div className="flex flex-wrap gap-1 flex-1 min-w-0">
          {effectiveOptions.map(s => (
            <button
              key={s.value}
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
          placeholder={t('ruleEditor.conditionControls.from')}
          value={from}
          onChange={e =>
            onChange({
              value: `${storedRangePart(fieldDef, e.target.value, unitFormatters.options)},${storedRangePart(fieldDef, to, unitFormatters.options)}`,
            })
          }
          className={inputClass + ' w-24'}
        />
        <span className="text-neutral-500 text-xs">–</span>
        <input
          type="number"
          placeholder={t('ruleEditor.conditionControls.to')}
          value={to}
          onChange={e =>
            onChange({
              value: `${storedRangePart(fieldDef, from, unitFormatters.options)},${storedRangePart(fieldDef, e.target.value, unitFormatters.options)}`,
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
          value={displayNumberValue(fieldDef, cond.value, unitFormatters.options)}
          onChange={e => onChange({ value: storedNumberValue(fieldDef, e.target.value, unitFormatters.options) })}
          placeholder={t('ruleEditor.conditionControls.valuePlaceholder')}
          className={inputClass + ' flex-1 min-w-0'}
        />
        {displayUnit && <span className="text-xs text-neutral-400">{displayUnit}</span>}
      </div>
    )
  }

  if (inputType === 'tag') {
    return (
      <select
        value={String(cond.value ?? '')}
        onChange={e => onChange({ value: e.target.value })}
        className={inputClass + ' flex-1 min-w-0'}
      >
        <option value="">{t('ruleEditor.conditionControls.chooseTag')}</option>
        {tags.map(tag => (
          <option key={tag.id} value={tag.name}>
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
          value={String(cond.value ?? '')}
          onChange={e => onChange({ value: e.target.value })}
          className={inputClass + ' w-full min-w-0'}
        >
          <option value="">{t('ruleEditor.conditionControls.chooseSegmentWithDots')}</option>
          {segmentOptions.map(segment => (
            <option key={segment.id} value={segment.id}>
              {segment.name}
            </option>
          ))}
          {cond.value && !selectedSegment && (
            <option value={String(cond.value)}>
              {t('ruleEditor.conditionControls.unlistedSegment', { id: String(cond.value) })}
            </option>
          )}
        </select>
        {selectedSegment && (
          <p className="text-[11px] text-neutral-500 dark:text-neutral-400">
            {segmentPreview(selectedSegment, t, unitFormatters.options)}
          </p>
        )}
      </div>
    )
  }

  if (inputType === 'geofence') {
    const gfVal: UnifiedGeofenceValue =
      cond.value && typeof cond.value === 'object' && cond.value.check
        ? (cond.value as UnifiedGeofenceValue)
        : { check: 'start', mode: 'inside', shape: 'circle', lat: 51.0, lon: 10.0, radius_m: 1000 }
    return (
      <div className="flex-1 min-w-0 w-full">
        <UnifiedGeofenceEditor value={gfVal} onChange={v => onChange({ value: v })} />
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

// ---------------------------------------------------------------------------
// Single condition row — two-level: Category → Field → Operator → Value
// ---------------------------------------------------------------------------

function ConditionRow({
  cond,
  onUpdate,
  onRemove,
  tags,
  gearList,
  recorders,
  sensors,
}: {
  cond: RuleCondition
  onUpdate: (patch: Partial<RuleCondition>) => void
  onRemove: () => void
  tags: Array<{ id: string; name: string; color: string }>
  gearList: Gear[]
  recorders?: Device[]
  sensors?: Device[]
}) {
  const { t, i18n } = useTranslation()
  const language = currentLanguage(i18n.language)
  const currentCat = findCategory(cond.field)
  const currentField = findFieldDef(cond.field)
  const isInternalField = !currentCat // geofence, is_round_trip etc.

  // For internal fields (non-category), show a simplified row
  if (isInternalField && currentField) {
    return (
      <div className={currentField.inputType === 'geofence' ? 'space-y-2' : 'flex items-center gap-2 flex-wrap'}>
        <span className="text-xs font-medium text-neutral-500 dark:text-neutral-400">
          {conditionFieldLabel(currentField, t, language)}
        </span>
        <ConditionValueEditor
          fieldDef={currentField}
          cond={cond}
          onChange={onUpdate}
          tags={tags}
          gearList={gearList}
          recorders={recorders}
          sensors={sensors}
        />
        <button
          type="button"
          onClick={onRemove}
          className="text-neutral-400 hover:text-rose-500 transition-colors flex-shrink-0 cursor-pointer"
          title={t('ruleEditor.conditionControls.removeCondition')}
        >
          <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
            <path
              fillRule="evenodd"
              d="M4.293 4.293a1 1 0 011.414 0L10 8.586l4.293-4.293a1 1 0 111.414 1.414L11.414 10l4.293 4.293a1 1 0 01-1.414 1.414L10 11.414l-4.293 4.293a1 1 0 01-1.414-1.414L8.586 10 4.293 5.707a1 1 0 010-1.414z"
              clipRule="evenodd"
            />
          </svg>
        </button>
      </div>
    )
  }

  const safeCat = currentCat ?? CONDITION_CATEGORIES[0]
  const safeField = currentField ?? safeCat.fields[0]
  const ops = opsForField(safeField)
  const isGeofence = safeField.inputType === 'geofence'

  function handleCategoryChange(catKey: string) {
    const cat = CONDITION_CATEGORIES.find(c => c.key === catKey) ?? CONDITION_CATEGORIES[0]
    const firstField = cat.fields[0]
    const firstOps = opsForField(firstField)
    onUpdate({ field: firstField.field, op: firstOps[0], value: defaultValueForField(firstField) })
  }

  function handleFieldChange(fieldName: string) {
    const fd = safeCat.fields.find(f => f.field === fieldName) ?? safeCat.fields[0]
    const fieldOps = opsForField(fd)
    onUpdate({ field: fd.field, op: fieldOps[0], value: defaultValueForField(fd) })
  }

  return (
    <div className={isGeofence ? 'space-y-2' : 'flex items-center gap-2 flex-wrap'}>
      {/* Selectors row — always flex */}
      <div className={isGeofence ? 'flex items-center gap-2 flex-wrap' : 'contents'}>
        {/* Category selector */}
        <select value={safeCat.key} onChange={e => handleCategoryChange(e.target.value)} className={inputClass}>
          {CONDITION_CATEGORIES.map(cat => (
            <option key={cat.key} value={cat.key}>
              {conditionCategoryLabel(cat, t)}
            </option>
          ))}
        </select>

        {/* Sub-field selector (only when category has > 1 field) */}
        {safeCat.fields.length > 1 && (
          <select value={cond.field} onChange={e => handleFieldChange(e.target.value)} className={inputClass}>
            {safeCat.fields.map(f => (
              <option key={f.field} value={f.field}>
                {conditionFieldLabel(f, t, language)}
              </option>
            ))}
          </select>
        )}

        {/* Operator selector (non-geofence only — geofence has no operator) */}
        {!isGeofence && ops.length > 1 && (
          <select value={cond.op} onChange={e => onUpdate({ op: e.target.value })} className={inputClass}>
            {ops.map(op => (
              <option key={op} value={op}>
                {operatorLabel(op, t)}
              </option>
            ))}
          </select>
        )}

        {/* Remove button for geofence rows (inside the header flex row, right-aligned) */}
        {isGeofence && (
          <button
            type="button"
            onClick={onRemove}
            className="text-neutral-400 hover:text-rose-500 transition-colors flex-shrink-0 cursor-pointer ml-auto"
            title={t('ruleEditor.conditionControls.removeCondition')}
          >
            <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
              <path
                fillRule="evenodd"
                d="M4.293 4.293a1 1 0 011.414 0L10 8.586l4.293-4.293a1 1 0 111.414 1.414L11.414 10l4.293 4.293a1 1 0 01-1.414 1.414L10 11.414l-4.293 4.293a1 1 0 01-1.414-1.414L8.586 10 4.293 5.707a1 1 0 010-1.414z"
                clipRule="evenodd"
              />
            </svg>
          </button>
        )}
      </div>

      {/* Value editor — inline for normal fields, second row for geofence */}
      <ConditionValueEditor
        fieldDef={safeField}
        cond={cond}
        onChange={onUpdate}
        tags={tags}
        gearList={gearList}
        recorders={recorders}
        sensors={sensors}
      />

      {/* Remove button for normal rows — at the end of the flex row after the value editor */}
      {!isGeofence && (
        <button
          type="button"
          onClick={onRemove}
          className="text-neutral-400 hover:text-rose-500 transition-colors flex-shrink-0 cursor-pointer"
          title={t('ruleEditor.conditionControls.removeCondition')}
        >
          <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
            <path
              fillRule="evenodd"
              d="M4.293 4.293a1 1 0 011.414 0L10 8.586l4.293-4.293a1 1 0 111.414 1.414L11.414 10l4.293 4.293a1 1 0 01-1.414 1.414L10 11.414l-4.293 4.293a1 1 0 01-1.414-1.414L8.586 10 4.293 5.707a1 1 0 010-1.414z"
              clipRule="evenodd"
            />
          </svg>
        </button>
      )}
    </div>
  )
}

// ---------------------------------------------------------------------------
// Condition Group
// ---------------------------------------------------------------------------

export function ConditionGroupBlock({
  group,
  groupIndex,
  totalGroups,
  onChange,
  onRemove,
  tags,
  gearList,
  recorders,
  sensors,
}: {
  group: RuleConditionGroup
  groupIndex: number
  totalGroups: number
  onChange: (g: RuleConditionGroup) => void
  onRemove: () => void
  tags: Array<{ id: string; name: string; color: string }>
  gearList: Gear[]
  recorders?: Device[]
  sensors?: Device[]
}) {
  const { t } = useTranslation()
  function addCondition() {
    onChange({ ...group, conditions: [...group.conditions, defaultCondition()] })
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
              cond={cond}
              onUpdate={patch => updateCondition(index, patch)}
              onRemove={() => removeCondition(index)}
              tags={tags}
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
        className="text-xs font-medium px-2.5 py-1 rounded border border-accent-DEFAULT/50 dark:border-orange-400/50 text-accent-600 dark:text-orange-400 hover:bg-accent-DEFAULT/10 dark:hover:bg-orange-400/10 transition-colors cursor-pointer"
      >
        {t('ruleEditor.conditionControls.addCondition')}
      </button>
    </div>
  )
}
