import { useState, useMemo, useEffect, useImperativeHandle, type ReactNode, type Ref } from 'react'
import { useTranslation } from 'react-i18next'
import type { Gear, GearDefaultModifiers, GearDefaultSportPredicate, GearComponent } from '@/api/types'
import { selectableSportTupleOptions, sportDetailLabel } from '@/lib/sportTaxonomy'
import { modifierLabel, type SportModifierKey } from '@/lib/sportModifiers'
import { GearApplicableModifierKeys } from '@/lib/generatedGearApplicableModifiers'
import { getActiveSchema, useGearSchemaQuery } from '@/lib/gearSchema'
import type { Attribute, EffectiveGearSchema, GearSchema, RecommendedAttribute } from '@/lib/gearSchema'
import {
  gearSchemaLabel,
  gearTypeNamed,
  gearTypeOptionsForScope,
  gearTypeAttributes,
  gearTypeScope,
  optionSetOptions,
  schemaAttributeDefaults,
} from '@/lib/gearSchemaHelpers'
import {
  GEAR_CATEGORY_SCOPES,
  gearCategoryLabel,
  type GearCategoryScope,
  type GearTypeOption,
} from '@/lib/gearSchemaTypes'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import type { SupportedLanguage } from '@/i18n/languages'
import ComponentSlotList from '@/components/gear/ComponentSlotList'
import { isAttributeVisible, type EvalContext } from '@/lib/gearConditionEval'
import SearchableEnumInput from '@/components/gear/inputs/SearchableEnumInput'
import RecursiveSubfieldRenderer from '@/components/gear/RecursiveSubfieldRenderer'
import WeightInput from '@/components/gear/inputs/WeightInput'
import { deepEqual } from '@/lib/deepEqual'
import { withoutEmptyValues } from '@/lib/emptyValue'
import { weightLabel } from '@/lib/technicalUnits'
import { useUser } from '@/providers/UserProvider'
import {
  fieldClass,
  FormActions,
  inputClass,
  linkButtonClass,
  mutedClass,
  secondaryClass,
} from '@/components/gear/workshop/controls'
import { isIdentityCodeKey } from '@/components/gear/workshop/identityCodes'

// ── Scope-aware placeholders ──────────────────────────────────────────────────

// ── Form prop types ───────────────────────────────────────────────────────────

interface GearFormProps {
  gear?: Gear | null
  /** The category new equipment starts in; it can be changed in the form. */
  categoryScope?: GearCategoryScope
  onSave: (data: Partial<Gear>) => void
  onCancel: () => void
  isSaving?: boolean
  /** Names the submit button when it leads to a review instead of saving. */
  submitLabel?: string
  /** Whether the parts list shows for the chosen type; it does by default. */
  showComponents?: (type: string) => boolean
  /** Fields right after type and name for the chosen type, owned by the caller. */
  renderStart?: (type: string) => ReactNode
  /** Further fields after the notes for the chosen type, owned by the caller. */
  renderExtras?: (type: string) => ReactNode
  /** The catalog for the chosen type; that of the account by default. */
  catalogFor?: (schema: EffectiveGearSchema, type: string) => EffectiveGearSchema
  /** Entries of another instance of this form to continue with. */
  draft?: GearFormDraft
  /** Holds the current entries, to continue with them in another instance. */
  draftRef?: Ref<GearFormDraft>
}

/** Everything entered in the form, saved or not. */
export interface GearFormDraft {
  name: string
  type: string
  customTypeLabel: string
  subType: string
  brand: string
  model: string
  purchasedAt: string
  defaultPredicateRows: GearPredicateRow[]
  attributeEdits: Record<string, unknown>
  modifiers: GearModifierValues
  notes: string
  /** Grams. */
  weightG?: number
  componentEdits: GearComponent[] | null
  chosenCategory: GearCategoryScope | ''
}

// ── Sport-predicate types (Plan-1-Konsum: GearApplicableModifierKeys) ─────────

type ModifierChoice = 'any' | 'true' | 'false'
type GearModifierValues = Partial<Record<SportModifierKey, boolean>>
const GEAR_DEFAULT_MODIFIER_KEYS = [...GearApplicableModifierKeys] as SportModifierKey[]
const GEAR_DEFAULT_HIDDEN_DUPLICATE_SPORTS = new Set(['hang_gliding', 'sky_diving'])
const GEAR_MODIFIER_ATTRIBUTE_KEY = 'bike.modifier'
const LOCAL_ID_PREFIX = 'local-'

interface GearPredicateRow {
  id: string
  sportKey: string
  modifiers: Partial<Record<SportModifierKey, ModifierChoice>>
}

interface GearPredicateOption {
  value: string
  label: string
}

// ── Main component ────────────────────────────────────────────────────────────

export default function GearForm({
  gear,
  categoryScope,
  onSave,
  onCancel,
  isSaving,
  submitLabel,
  showComponents,
  renderStart,
  renderExtras,
  catalogFor = (schema: EffectiveGearSchema) => schema,
  draft,
  draftRef,
}: GearFormProps) {
  const { t, i18n } = useTranslation()
  const { units } = useUser()
  const language = supportedLanguageFrom(i18n.language)
  const { data: catalog, isLoading: isLoadingCatalog } = useGearSchemaQuery()
  const baseSportOptions = useMemo(() => {
    const tupleOptions = selectableSportTupleOptions(language)
    const parentsWithSubtypes = new Set(tupleOptions.filter(option => option.subType).map(option => option.value))

    return tupleOptions
      .filter(option => option.subType || !GEAR_DEFAULT_HIDDEN_DUPLICATE_SPORTS.has(option.value))
      .map(option => ({
        value: sportTupleKey(option.value, option.subType),
        label: option.subType
          ? sportDetailLabel(option.value, option.subType, language)
          : parentsWithSubtypes.has(option.value)
            ? t('gearPages.form.allSportSubtypes', { label: option.label })
            : option.label,
      }))
  }, [language, t])

  const [name, setName] = useState(draft?.name ?? gear?.name ?? '')
  const [type, setType] = useState(draft?.type ?? gear?.type ?? '')
  const schema = catalogFor(catalog?.schema ?? getActiveSchema(), type)
  const [customTypeLabel, setCustomTypeLabel] = useState(draft?.customTypeLabel ?? '')
  const [subType, setSubType] = useState(draft?.subType ?? gear?.sub_type ?? '')
  const [brand, setBrand] = useState(draft?.brand ?? gear?.brand ?? '')
  const [model, setModel] = useState(draft?.model ?? gear?.model ?? '')
  const [purchasedAt, setPurchasedAt] = useState(draft?.purchasedAt ?? gear?.purchased_at?.split('T')[0] ?? '')
  const [defaultPredicateRows, setDefaultPredicateRows] = useState<GearPredicateRow[]>(
    () => draft?.defaultPredicateRows ?? predicateRowsFromGear(gear),
  )
  const [attributeEdits, setAttributeEdits] = useState<Record<string, unknown>>(draft?.attributeEdits ?? {})
  const [modifiers, setModifiers] = useState<GearModifierValues>(() => draft?.modifiers ?? modifierValuesFromGear(gear))
  const [notes, setNotes] = useState(draft?.notes ?? gear?.notes ?? '')
  const [weightG, setWeightG] = useState(draft ? draft.weightG : (gear?.weight_g ?? undefined))
  const [componentEdits, setComponentEdits] = useState<GearComponent[] | null>(draft?.componentEdits ?? null)
  const components = componentEdits ?? gear?.components ?? []

  // Derive scope: prefer explicit prop, then derive from type, then fallback to 'other'.
  const sameType = gear?.type === type
  const [chosenCategory, setChosenCategory] = useState<GearCategoryScope | ''>(
    draft?.chosenCategory ?? (gear ? '' : (categoryScope ?? '')),
  )
  useImperativeHandle(draftRef, () => ({
    name,
    type,
    customTypeLabel,
    subType,
    brand,
    model,
    purchasedAt,
    defaultPredicateRows,
    attributeEdits,
    modifiers,
    notes,
    weightG,
    componentEdits,
    chosenCategory,
  }))
  const scope = (gear ? categoryScope : chosenCategory) || gearTypeScope(schema, type, sameType ? gear?.scope : null)
  // Counts up to restart the type search once a category change drops the chosen type.
  const [typeSearch, setTypeSearch] = useState(0)
  // New equipment without a category is searched across all of them; its type then names the category.
  const allCategories = !gear && !chosenCategory
  const attributesOf = (typeKey: string): Record<string, unknown> => ({
    ...(!gear ? schemaAttributeDefaults(schema.gearTypes, typeKey, catalog?.schema.gearAttributeDefaults) : {}),
    ...gear?.attributes,
    ...attributeEdits,
  })
  const attributes = attributesOf(type)

  // Schema-driven type options scoped to the current category.
  const typeOptions = useMemo((): GearTypeOption[] => {
    const scoped = allCategories
      ? [
          ...new Map(
            GEAR_CATEGORY_SCOPES.flatMap(category => gearTypeOptionsForScope(schema, category, language)).map(
              option => [option.value, option],
            ),
          ).values(),
        ]
      : gearTypeOptionsForScope(schema, scope, language)
    if (type && !scoped.some(opt => opt.value === type)) {
      const current = schema.gearTypes.find(gt => gt.key === type)
      if (current) return [{ value: current.key, label: gearSchemaLabel(current, language) }, ...scoped]
      if (type === gear?.type) return [{ value: type, label: type }, ...scoped]
    }
    return scoped
  }, [schema, scope, allCategories, type, language, gear?.type])

  // Auto-select single option for new gear (no gear.id) in 'other' scope.
  useEffect(() => {
    if (!isLoadingCatalog && !gear && !type && chosenCategory === 'other' && typeOptions.length === 1) {
      setType(typeOptions[0].value)
    }
  }, [gear, isLoadingCatalog, chosenCategory, type, typeOptions])

  const named = (text: string) => gearTypeNamed(schema, text, allCategories ? undefined : scope, language)
  const selectedSchemaType = schema.gearTypes.find(gt => gt.key === type)
  const showCustomSubType = type !== '' && (!selectedSchemaType || type === 'other')
  const attributeFields = (typeKey: string, values: Record<string, unknown>) =>
    typeKey
      ? gearTypeAttributes(schema, typeKey, values).filter(
          // Catalog-wide codes such as the model year have their own inputs.
          attr => attr.key !== GEAR_MODIFIER_ATTRIBUTE_KEY && !isIdentityCodeKey(attr.key),
        )
      : []
  const selectedAttributes = attributeFields(type, attributes)
  const hasSlots = (showComponents?.(type) ?? true) && (selectedSchemaType?.slots?.length ?? 0) > 0

  const sportOptions = useMemo(
    () => optionsIncludingCurrentRows(baseSportOptions, defaultPredicateRows, language),
    [baseSportOptions, defaultPredicateRows, language],
  )
  const duplicateDefaultRowIds = useMemo(() => duplicatePredicateRowIds(defaultPredicateRows), [defaultPredicateRows])
  const hasDuplicateDefaultPredicates = duplicateDefaultRowIds.size > 0

  function setAttribute(key: string, value: unknown) {
    setAttributeEdits(prev => ({ ...prev, [key]: value }))
  }

  function setModifier(key: SportModifierKey, value: boolean) {
    setModifiers(prev => ({ ...prev, [key]: value }))
  }

  function handleComponentSave(data: Partial<GearComponent>, existingId?: string) {
    if (existingId) {
      const current = components.find(component => component.id === existingId)
      if (!current) return
      const updated = { ...current, ...data }
      if (!deepEqual(current, updated)) {
        setComponentEdits(components.map(component => (component.id === existingId ? updated : component)))
      }
    } else {
      // Generate a local placeholder id until backend assigns a real one.
      const localId = `${LOCAL_ID_PREFIX}${Date.now()}`
      const component: GearComponent = {
        ...data,
        id: localId,
        gear_id: gear?.id ?? '',
        name: data.name ?? data.type ?? '',
        type: data.type ?? '',
        slot_key: data.slot_key ?? null,
        total_distance_m: data.total_distance_m ?? 0,
        total_elevation_gain_m: data.total_elevation_gain_m ?? 0,
        total_elevation_loss_m: data.total_elevation_loss_m ?? 0,
        total_moving_time_s: data.total_moving_time_s ?? 0,
        total_time_s: data.total_time_s ?? 0,
        total_activities: data.total_activities ?? 0,
        is_retired: data.is_retired ?? false,
        status: data.status ?? 'active',
        attributes: data.attributes ?? null,
      }
      setComponentEdits([...components, component])
    }
  }

  // Persists the reorder of free (non-slotted) components into form state so
  // it round-trips through Submit. Slotted components keep their slot-driven
  // order; only the unslotted tail is reordered by the DnD handler.
  function handleFreeComponentReorder(orderedIds: string[]) {
    const slotted = components.filter(component => !!component.slot_key)
    const freeById = new Map(components.filter(component => !component.slot_key).map(c => [c.id, c]))
    const reorderedFree: GearComponent[] = []
    for (const id of orderedIds) {
      const match = freeById.get(id)
      if (match) {
        reorderedFree.push(match)
        freeById.delete(id)
      }
    }
    // Preserve components omitted by an out-of-date reorder event.
    setComponentEdits([...slotted, ...reorderedFree, ...freeById.values()])
  }

  function handleTypeChange(nextType: string) {
    setType(nextType)
    if (nextType) setCustomTypeLabel('')
    if (type !== nextType && schema.gearTypes.some(gt => gt.key === nextType)) {
      setSubType('')
    }
  }

  function handleCategoryChange(next: GearCategoryScope | '') {
    setChosenCategory(next)
    // A type of another category would contradict the choice.
    if (next && type && !gearTypeOptionsForScope(schema, next, language).some(option => option.value === type)) {
      handleTypeChange('')
      setTypeSearch(count => count + 1)
    }
  }

  function addDefaultPredicate() {
    const sportKey = sportOptions[0]?.value ?? 'generic'
    setDefaultPredicateRows(prev => [...prev, newPredicateRow(prev.length, sportKey)])
  }

  function updateDefaultPredicate(index: number, patch: Partial<GearPredicateRow>) {
    setDefaultPredicateRows(prev => prev.map((row, rowIndex) => (rowIndex === index ? { ...row, ...patch } : row)))
  }

  function removeDefaultPredicate(index: number) {
    setDefaultPredicateRows(prev => prev.filter((_, rowIndex) => rowIndex !== index))
  }

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    // A name typed in full is that type, also without picking it from the list.
    const chosenType = type || (named(customTypeLabel) ?? '')
    const customType = chosenType ? '' : customTypeLabel.trim()
    const payloadType = chosenType || (customType ? 'other' : '')
    if (!name.trim() || !payloadType) return
    if (hasDuplicateDefaultPredicates) return
    const defaultSportPredicates = predicatesFromRows(defaultPredicateRows)
    const payloadSubType = chosenType
      ? showCustomSubType || sameType
        ? subType.trim() || null
        : null
      : customType || null

    const values = attributesOf(chosenType)
    const allowedAttributeKeys = new Set(attributeFields(chosenType, values).map(attr => attr.key))
    const isMullet = values[MULLET_WHEEL_PAIR.unified] === 'mullet'
    const payloadAttributes = Object.fromEntries(
      Object.entries(withoutEmptyValues(values)).filter(([key]) => {
        if (key === GEAR_MODIFIER_ATTRIBUTE_KEY) return false
        if (
          !allowedAttributeKeys.has(key) &&
          !isIdentityCodeKey(key) &&
          !(sameType && Object.hasOwn(gear?.attributes ?? {}, key))
        )
          return false
        if ((key === MULLET_WHEEL_PAIR.front || key === MULLET_WHEEL_PAIR.rear) && !isMullet) return false
        return true
      }),
    )
    const payloadModifiers = Object.fromEntries(
      Object.entries(scope === 'bike' ? modifiers : {}).filter(([, value]) => value === true),
    )
    const payloadComponents = hasSlots
      ? componentEdits?.map(component =>
          component.id.startsWith(LOCAL_ID_PREFIX) ? { ...component, id: '' } : component,
        )
      : undefined

    onSave({
      name: name.trim(),
      ...(!sameType ? { type: payloadType } : {}),
      scope: type || !chosenType || chosenCategory ? scope : gearTypeScope(schema, chosenType, null),
      sub_type: payloadSubType,
      brand: brand.trim() || null,
      model: model.trim() || null,
      purchased_at: purchasedAt || null,
      applicable_sport_predicates: defaultSportPredicates,
      notes: notes.trim() || null,
      ...(!sameType || Object.keys(attributeEdits).length > 0 ? { attributes: payloadAttributes } : {}),
      modifiers: payloadModifiers,
      weight_g: weightG ?? null,
      ...(payloadComponents ? { components: payloadComponents } : {}),
    })
  }

  // In the order of the fields: existing equipment starts with its name, new equipment with its type.
  const missing = [
    !type && !customTypeLabel.trim() && t('gearPages.form.typeRequiredError'),
    !name.trim() && t('gearPages.form.nameRequiredError'),
  ]
  const problem =
    (gear ? [...missing].reverse() : missing).find(text => !!text) ||
    (hasDuplicateDefaultPredicates ? t('workshop.editor.errors.above') : undefined)

  const nameField = (
    <div className={fieldClass}>
      <label htmlFor="gear-name">{t('gearPages.form.nameRequired')}</label>
      <input
        id="gear-name"
        type="text"
        value={name}
        onChange={e => setName(e.target.value)}
        required
        className={inputClass}
        placeholder={t(`gearPages.form.placeholders.name.${scope}`)}
      />
    </div>
  )

  return (
    <form onSubmit={handleSubmit} className="space-y-4">
      {gear && nameField}

      {!gear && (
        <div className={fieldClass}>
          <label htmlFor="gear-category">{t('gearPages.form.category')}</label>
          <select
            id="gear-category"
            value={chosenCategory || (type ? scope : '')}
            onChange={e => handleCategoryChange(e.target.value as GearCategoryScope | '')}
            required
            className={inputClass}
          >
            <option value="">{t('gearPages.form.chooseCategory')}</option>
            {GEAR_CATEGORY_SCOPES.map(category => (
              <option key={category} value={category}>
                {gearCategoryLabel(category, language)}
              </option>
            ))}
          </select>
        </div>
      )}

      {/* Type — schema-driven searchable combobox */}
      <SearchableOptionSelect
        key={typeSearch}
        label={t('gearPages.form.type')}
        value={type}
        options={typeOptions}
        placeholder={t('gearPages.form.searchType')}
        listboxLabel={t('gearPages.form.typeSuggestions')}
        onChange={handleTypeChange}
        onCustomValueChange={setCustomTypeLabel}
        named={named}
      />
      {!type && customTypeLabel.trim() && !named(customTypeLabel) && (
        <p className={mutedClass}>{t('gearPages.form.customTypeHint', { value: customTypeLabel.trim() })}</p>
      )}

      {/* Custom sub-type for schema-unknown types */}
      {showCustomSubType && (
        <div className={fieldClass}>
          <label htmlFor="gear-sub-type">{t('gearPages.form.subType')}</label>
          <input
            id="gear-sub-type"
            type="text"
            value={subType}
            onChange={e => setSubType(e.target.value)}
            className={inputClass}
            placeholder={t(`gearPages.form.placeholders.subType.${scope}`)}
          />
        </div>
      )}

      {!gear && nameField}

      {renderStart?.(type)}

      {scope === 'bike' && <GearModifierToggles values={modifiers} onChange={setModifier} />}

      {/* Brand & Model */}
      <div className="grid grid-cols-2 gap-4">
        <div className={fieldClass}>
          <label htmlFor="gear-brand">{t('gearPages.form.brand')}</label>
          <input
            id="gear-brand"
            type="text"
            value={brand}
            onChange={e => setBrand(e.target.value)}
            className={inputClass}
          />
        </div>
        <div className={fieldClass}>
          <label htmlFor="gear-model">{t('gearPages.form.model')}</label>
          <input
            id="gear-model"
            type="text"
            value={model}
            onChange={e => setModel(e.target.value)}
            className={inputClass}
          />
        </div>
      </div>

      {/* Purchased at & Weight */}
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div className={fieldClass}>
          <label htmlFor="gear-purchased-at">{t('gearPages.form.purchaseDate')}</label>
          <input
            id="gear-purchased-at"
            type="date"
            value={purchasedAt}
            onChange={e => setPurchasedAt(e.target.value)}
            className={inputClass}
          />
        </div>
        <div className={fieldClass}>
          <label htmlFor="gear-weight">{weightLabel(units, t)}</label>
          <WeightInput
            id="gear-weight"
            value={weightG}
            onChange={setWeightG}
            className={inputClass}
            placeholder={units === 'metric' ? t(`gearPages.form.placeholders.weight.${scope}`) : undefined}
          />
        </div>
      </div>

      {/* Schema-driven attribute fields (top-level, always inline) */}
      {selectedAttributes.length > 0 && (
        <GearAttributeFields
          schema={schema}
          language={language}
          attributes={selectedAttributes}
          values={attributes}
          recommended={selectedSchemaType?.recommended?.attributes}
          onChange={setAttribute}
        />
      )}

      {/* Slot-aware component list — only for gear types that define slots (e.g. bikes) */}
      {hasSlots && selectedSchemaType && (
        <div className="space-y-2">
          <p className="text-sm font-medium">{t('gearPages.components.title')}</p>
          <ComponentSlotList
            gearType={selectedSchemaType}
            schema={schema}
            components={components}
            gearAttributes={attributes}
            onComponentSave={handleComponentSave}
            onFreeComponentReorder={handleFreeComponentReorder}
          />
        </div>
      )}

      {/* Sport predicate assignment (Plan-1 predicate-based, GearApplicableModifierKeys) */}
      <div role="group" aria-labelledby="gear-default-sports" className="space-y-2">
        <p id="gear-default-sports" className="text-sm font-medium">
          {t('gearPages.form.defaultSports')}
        </p>
        <div className="space-y-2">
          {defaultPredicateRows.map((row, index) => {
            const duplicated = duplicateDefaultRowIds.has(row.id)
            return (
              <div key={row.id} className="space-y-1">
                <div className="grid grid-cols-1 lg:grid-cols-[minmax(0,2fr)_repeat(3,minmax(7rem,0.8fr))_auto] gap-2 items-end">
                  <label className={fieldClass}>
                    {t('gearPages.form.sportType')}
                    <select
                      aria-label={t('gearPages.form.defaultSportAria', { index: index + 1 })}
                      value={row.sportKey}
                      onChange={e => updateDefaultPredicate(index, { sportKey: e.target.value })}
                      aria-invalid={duplicated}
                      className={inputClass}
                    >
                      {sportOptions.map(option => (
                        <option key={option.value} value={option.value}>
                          {option.label}
                        </option>
                      ))}
                    </select>
                  </label>
                  {GEAR_DEFAULT_MODIFIER_KEYS.map(key => (
                    <ModifierSelect
                      key={key}
                      label={modifierLabel(key)}
                      ariaLabel={t('gearPages.form.defaultModifierAria', {
                        index: index + 1,
                        label: modifierLabel(key),
                      })}
                      value={row.modifiers[key] ?? 'any'}
                      onChange={value =>
                        updateDefaultPredicate(index, {
                          modifiers: { ...row.modifiers, [key]: value },
                        })
                      }
                    />
                  ))}
                  <button
                    type="button"
                    aria-label={t('gearPages.form.removeDefaultAria', { index: index + 1 })}
                    onClick={() => removeDefaultPredicate(index)}
                    className={secondaryClass}
                  >
                    {t('gearPages.actions.remove')}
                  </button>
                </div>
                {duplicated && (
                  <p className="text-xs text-rose-600 dark:text-rose-400">{t('gearPages.form.duplicateDefault')}</p>
                )}
              </div>
            )
          })}
          <button type="button" data-edits onClick={addDefaultPredicate} className={linkButtonClass}>
            {t('gearPages.form.addDefault')}
          </button>
        </div>
      </div>

      {/* Notes */}
      <div className={fieldClass}>
        <label htmlFor="gear-notes">{t('gearPages.form.notes')}</label>
        <textarea
          id="gear-notes"
          value={notes}
          onChange={e => setNotes(e.target.value)}
          rows={3}
          className={`${inputClass} resize-none`}
        />
      </div>

      {renderExtras?.(type)}

      {/* Actions */}
      <FormActions
        problem={problem}
        busy={isSaving && t('gearPages.actions.saving')}
        label={submitLabel ?? t('gearPages.actions.save')}
        onClose={onCancel}
      />
    </form>
  )
}

function GearModifierToggles({
  values,
  onChange,
}: {
  values: GearModifierValues
  onChange: (key: SportModifierKey, value: boolean) => void
}) {
  const { t } = useTranslation()
  return (
    <fieldset className="rounded-lg border border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900/40 px-3 py-3">
      <legend className="px-1 text-sm font-medium">{t('gearPages.form.features')}</legend>
      <div className="flex flex-wrap gap-x-5 gap-y-2">
        {GEAR_DEFAULT_MODIFIER_KEYS.map(key => (
          <label key={key} className="inline-flex items-center gap-2 text-sm cursor-pointer">
            <input
              type="checkbox"
              checked={values[key] === true}
              onChange={e => onChange(key, e.target.checked)}
              className="h-4 w-4 rounded border-neutral-300 text-accent-DEFAULT focus:ring-2 focus:ring-accent-DEFAULT"
            />
            <span>{modifierLabel(key)}</span>
          </label>
        ))}
      </div>
    </fieldset>
  )
}

// ── Schema-driven attribute fields ───────────────────────────────────────────
//
// Renders the gear-level attribute fields with:
//   - visibility filtering via isAttributeVisible
//   - recommended values surfaced at the top of dropdowns
//   - custom free-text entry for constrained fields
//   - mullet wheel-size mode (wheel_size = mullet reveals front/rear pickers)
//   - kombi side-by-side layout for shock eye-to-eye + stroke fields

const MULLET_WHEEL_PAIR = {
  front: 'bike.wheel_size_front',
  rear: 'bike.wheel_size_rear',
  unified: 'bike.wheel_size',
} as const

interface GearAttributeFieldsProps {
  schema: GearSchema
  language: ReturnType<typeof supportedLanguageFrom>
  attributes: Attribute[]
  values: Record<string, unknown>
  recommended?: RecommendedAttribute[]
  onChange: (key: string, value: unknown) => void
}

function GearAttributeFields({
  schema,
  language,
  attributes,
  values,
  recommended,
  onChange,
}: GearAttributeFieldsProps) {
  const { t } = useTranslation()
  // Build eval context for visibility: self = current gear attributes
  const evalCtx: EvalContext = useMemo(() => ({ self: values, gear: values }), [values])

  // Build a recommended map: attr.key → recommended values[]
  const recommendedMap = useMemo(() => {
    const m = new Map<string, (string | number | boolean)[]>()
    for (const ra of recommended ?? []) {
      if (ra.values && ra.values.length > 0) m.set(ra.key, ra.values)
    }
    return m
  }, [recommended])

  // Determine which attributes to skip entirely vs. show (visibility + mullet)
  const mulletEnabled = values[MULLET_WHEEL_PAIR.unified] === 'mullet'
  const skippedKeys = useMemo(() => {
    const s = new Set<string>()
    s.add(MULLET_WHEEL_PAIR.rear)
    if (!mulletEnabled) {
      s.add(MULLET_WHEEL_PAIR.front)
    }
    return s
  }, [mulletEnabled])

  // Build kombi-group membership map from schema: group key → attributes in order.
  // Attributes without a kombiGroup are not in this map.
  const kombiGroups = useMemo(() => {
    const map = new Map<string, Attribute[]>()
    for (const attr of attributes) {
      if (!attr.kombiGroup) continue
      const existing = map.get(attr.kombiGroup)
      if (existing) existing.push(attr)
      else map.set(attr.kombiGroup, [attr])
    }
    return map
  }, [attributes])

  // Track which kombi groups have already been rendered so we only emit them once.
  const renderedKombiGroups = new Set<string>()

  const rows: React.ReactNode[] = []

  for (const attr of attributes) {
    if (skippedKeys.has(attr.key)) continue

    // Visibility check (same_item mode for gear-level attributes)
    if (!isAttributeVisible(attr, evalCtx, { mode: 'same_item' })) continue

    // Mullet expanded pickers (front + rear side-by-side)
    if (attr.key === MULLET_WHEEL_PAIR.front && mulletEnabled) {
      // Find rear attr
      const rearAttr = attributes.find(a => a.key === MULLET_WHEEL_PAIR.rear)
      rows.push(
        <div key="mullet-pickers" className="col-span-full grid grid-cols-2 gap-4">
          <GearAttributeInput
            schema={schema}
            language={language}
            attr={attr}
            values={values}
            recommendedValues={recommendedMap.get(attr.key)}
            onChange={onChange}
          />
          {rearAttr && (
            <GearAttributeInput
              schema={schema}
              language={language}
              attr={rearAttr}
              values={values}
              recommendedValues={recommendedMap.get(rearAttr.key)}
              onChange={onChange}
            />
          )}
        </div>,
      )
      continue
    }

    // Schema-driven kombi-group: attributes sharing the same kombiGroup render
    // side-by-side. The first member triggers the group render; subsequent members
    // are skipped via renderedKombiGroups.
    if (attr.kombiGroup) {
      if (renderedKombiGroups.has(attr.kombiGroup)) continue
      renderedKombiGroups.add(attr.kombiGroup)

      const groupAttrs = (kombiGroups.get(attr.kombiGroup) ?? []).filter(a =>
        isAttributeVisible(a, evalCtx, { mode: 'same_item' }),
      )

      // The generator enforces exactly 2; log a warning when that invariant is
      // violated at runtime (schema downgrade or generator bug).
      if (groupAttrs.length !== 2) {
        console.warn(
          `kombi_group "${attr.kombiGroup}" has ${groupAttrs.length} visible members; expected 2. Rendering as plain fields.`,
        )
        for (const ga of groupAttrs) {
          rows.push(
            <GearAttributeInput
              key={ga.key}
              schema={schema}
              language={language}
              attr={ga}
              values={values}
              recommendedValues={recommendedMap.get(ga.key)}
              onChange={onChange}
            />,
          )
        }
        continue
      }

      const [attrA, attrB] = groupAttrs
      // Build a compact readout for numeric kombi pairs (e.g. shock dimensions).
      const valA = values[attrA.key]
      const valB = values[attrB.key]
      const kombiReadout = valA && valB ? `${String(valA)}×${String(valB)} mm` : null

      rows.push(
        <div key={`kombi-${attr.kombiGroup}`} className="col-span-full space-y-1">
          <div className="grid grid-cols-2 gap-4">
            <GearAttributeInput
              schema={schema}
              language={language}
              attr={attrA}
              values={values}
              recommendedValues={recommendedMap.get(attrA.key)}
              onChange={onChange}
            />
            <GearAttributeInput
              schema={schema}
              language={language}
              attr={attrB}
              values={values}
              recommendedValues={recommendedMap.get(attrB.key)}
              onChange={onChange}
            />
          </div>
          {kombiReadout && (
            <p className="text-xs text-neutral-500 dark:text-neutral-400">
              {t('gearPages.form.installationLength')}:{' '}
              <span className="font-medium text-neutral-700 dark:text-neutral-300">{kombiReadout}</span>
            </p>
          )}
        </div>,
      )
      continue
    }

    rows.push(
      <GearAttributeInput
        key={attr.key}
        schema={schema}
        language={language}
        attr={attr}
        values={values}
        recommendedValues={recommendedMap.get(attr.key)}
        onChange={onChange}
      />,
    )
  }

  if (rows.length === 0) return null

  return <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">{rows}</div>
}

// ── Single gear attribute input ───────────────────────────────────────────────

interface GearAttributeInputProps {
  schema: GearSchema
  language: ReturnType<typeof supportedLanguageFrom>
  attr: Attribute
  values: Record<string, unknown>
  recommendedValues?: (string | number | boolean)[]
  onChange: (key: string, value: unknown) => void
}

function GearAttributeInput({ schema, language, attr, values, recommendedValues, onChange }: GearAttributeInputProps) {
  const { t } = useTranslation()
  const currentValue = String(values[attr.key] ?? '')
  const inputId = `gear-attr-${attr.key}`

  const opts = optionSetOptions(schema, attr.optionSetKey)
  const hasOptions = opts.length > 0

  // Recommended option keys for quick lookup
  const recommendedSet = useMemo(() => new Set((recommendedValues ?? []).map(v => String(v))), [recommendedValues])

  // Split opts into recommended-first, then rest. The shared searchable input
  // accepts custom values directly; no native-select sentinel is needed.
  const sortedOpts = useMemo(() => {
    if (!recommendedValues || recommendedValues.length === 0 || opts.length === 0) return null
    const rec = opts.filter(o => recommendedSet.has(o.key))
    const rest = opts.filter(o => !recommendedSet.has(o.key))
    return { rec, rest }
  }, [opts, recommendedValues, recommendedSet])
  const searchableOptions = useMemo(() => {
    if (!sortedOpts) return opts
    return [
      ...sortedOpts.rec.map(opt => ({
        ...opt,
        displayLabel: t('gearPages.form.recommendedOption', {
          label: gearSchemaLabel(opt, language),
        }),
      })),
      ...sortedOpts.rest,
    ]
  }, [opts, sortedOpts, language, t])
  const inputOptions = searchableOptions ?? opts
  const attrLabel = gearSchemaLabel(attr, language)

  if (attr.subfields?.length || ['unit_number', 'multi_enum', 'boolean'].includes(attr.valueType)) {
    return (
      <RecursiveSubfieldRenderer
        subfields={[attr]}
        values={values}
        prefix="gear"
        depth={1}
        onChange={onChange}
        resolveOptions={key => optionSetOptions(schema, key)}
        evalCtx={{ self: values, gear: values }}
      />
    )
  }

  if (hasOptions) {
    return (
      <label className={fieldClass}>
        {attrLabel}
        <SearchableEnumInput
          id={inputId}
          value={currentValue}
          options={inputOptions}
          onChange={v => onChange(attr.key, v)}
          allowFreeText
          compact
        />
      </label>
    )
  }

  // No options: text / number input
  return (
    <label className={fieldClass}>
      {attrLabel}
      <input
        id={inputId}
        type={attr.valueType === 'number' ? 'number' : 'text'}
        step={attr.valueType === 'number' ? 'any' : undefined}
        value={currentValue}
        onChange={e => {
          const value = e.target.value
          onChange(attr.key, attr.valueType === 'number' && value !== '' ? e.target.valueAsNumber : value)
        }}
        className={inputClass}
      />
    </label>
  )
}

// ── Schema-driven searchable type select ──────────────────────────────────────

function SearchableOptionSelect({
  label,
  value,
  options,
  placeholder,
  listboxLabel,
  onChange,
  onCustomValueChange,
  named,
}: {
  label: string
  value: string
  options: GearTypeOption[]
  placeholder: string
  listboxLabel: string
  onChange: (value: string) => void
  onCustomValueChange?: (value: string) => void
  /** The type with exactly this name, chosen when the field is left. */
  named: (text: string) => string | undefined
}) {
  const { t } = useTranslation()
  const inputId = `${label.toLowerCase()}-combobox`
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const selected = options.find(opt => opt.value === value)

  useEffect(() => {
    if (selected) setQuery(selected.label)
  }, [selected])

  const filtered = useMemo(() => {
    const needle = query.trim().toLowerCase()
    if (!needle || selected?.label === query) return options
    // Type keys carry short forms the labels spell out, such as "mtb".
    return options.filter(
      opt => opt.label.toLowerCase().includes(needle) || opt.value.toLowerCase().split('.').includes(needle),
    )
  }, [options, query, selected])
  const customValue = selected?.label === query ? '' : query.trim()
  const exactOption = options.some(opt => opt.label.toLowerCase() === customValue.toLowerCase())
  const showCustomOption = customValue !== '' && !exactOption

  function choose(opt: GearTypeOption) {
    onChange(opt.value)
    onCustomValueChange?.('')
    setQuery(opt.label)
    setOpen(false)
  }

  function chooseCustom() {
    onChange('')
    onCustomValueChange?.(customValue)
    setQuery(customValue)
    setOpen(false)
  }

  return (
    <div
      className="relative"
      onBlur={e => {
        const nextFocus = e.relatedTarget as Node | null
        if (nextFocus && e.currentTarget.contains(nextFocus)) return
        const type = value ? undefined : named(query)
        if (type) {
          onChange(type)
          onCustomValueChange?.('')
        }
        setOpen(false)
      }}
    >
      <div className={fieldClass}>
        <label htmlFor={inputId}>{label} *</label>
        <input
          id={inputId}
          role="combobox"
          aria-label={label}
          aria-expanded={open}
          aria-controls={`${inputId}-listbox`}
          aria-autocomplete="list"
          value={query}
          onFocus={() => setOpen(true)}
          onClick={() => setOpen(true)}
          onKeyDown={e => {
            if (e.key === 'Escape') {
              setOpen(false)
              e.currentTarget.blur()
            }
          }}
          onChange={e => {
            const nextQuery = e.target.value
            setQuery(nextQuery)
            setOpen(true)
            if (value) onChange('')
            onCustomValueChange?.(nextQuery.trim())
          }}
          placeholder={placeholder}
          className={inputClass}
        />
      </div>
      {open && (
        <div
          id={`${inputId}-listbox`}
          role="listbox"
          aria-label={listboxLabel}
          className="absolute z-20 mt-1 max-h-64 w-full overflow-y-auto rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 shadow-lg"
        >
          {filtered.length > 0 || showCustomOption ? (
            <>
              {filtered.map(opt => (
                <button
                  key={opt.value}
                  type="button"
                  role="option"
                  aria-selected={opt.value === value}
                  onMouseDown={e => e.preventDefault()}
                  onClick={() => choose(opt)}
                  className="block w-full px-3 py-2 text-left text-sm text-neutral-800 dark:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer"
                >
                  {opt.label}
                </button>
              ))}
              {showCustomOption && (
                <button
                  type="button"
                  role="option"
                  aria-selected={false}
                  onMouseDown={e => e.preventDefault()}
                  onClick={chooseCustom}
                  className="block w-full px-3 py-2 text-left text-sm text-neutral-900 dark:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer"
                >
                  {t('gearPages.form.useCustomType', { value: customValue })}
                </button>
              )}
            </>
          ) : (
            <div className="px-3 py-2 text-sm text-neutral-400">{t('gearPages.form.noMatches')}</div>
          )}
        </div>
      )}
    </div>
  )
}

// ── Modifier select for predicate rows ────────────────────────────────────────

function ModifierSelect({
  label,
  ariaLabel,
  value,
  onChange,
}: {
  label: string
  ariaLabel: string
  value: ModifierChoice
  onChange: (value: ModifierChoice) => void
}) {
  const { t } = useTranslation()
  return (
    <label className={fieldClass}>
      {label}
      <select
        aria-label={ariaLabel}
        value={value}
        onChange={e => onChange(e.target.value as ModifierChoice)}
        className={inputClass}
      >
        <option value="any">{t('gearPages.form.modifierAny')}</option>
        <option value="true">{t('gearPages.form.yes')}</option>
        <option value="false">{t('gearPages.form.no')}</option>
      </select>
    </label>
  )
}

// ── Predicate row helpers ─────────────────────────────────────────────────────

function predicateRowsFromGear(gear: Gear | null | undefined): GearPredicateRow[] {
  const predicates = gear?.applicable_sport_predicates ?? []
  return predicates.map((predicate, index) => predicateRowFromPredicate(predicate, index))
}

function modifierValuesFromGear(gear: Gear | null | undefined): GearModifierValues {
  const out: GearModifierValues = {}
  const rawModifiers = gear?.modifiers ?? {}
  for (const key of GEAR_DEFAULT_MODIFIER_KEYS) {
    const value = rawModifiers[key]
    if (value === true || value === 'true') out[key] = true
  }

  const legacyModifier = String(
    (gear?.attributes as Record<string, unknown> | null | undefined)?.[GEAR_MODIFIER_ATTRIBUTE_KEY] ?? '',
  )
  if (legacyModifier === 'ebike' || legacyModifier === 'ebike.speed') out.is_electric = true
  if (legacyModifier === 'virtual') out.is_virtual = true
  return out
}

function predicateRowFromPredicate(predicate: GearDefaultSportPredicate, index: number): GearPredicateRow {
  const modifiers = predicate.modifiers ?? {}
  return {
    id: `default-${index}`,
    sportKey: sportTupleKey(predicate.sport_type, predicate.sub_type ?? undefined),
    modifiers: Object.fromEntries(
      GEAR_DEFAULT_MODIFIER_KEYS.map(key => [key, modifierChoice(modifiers[key as keyof GearDefaultModifiers])]),
    ),
  }
}

function newPredicateRow(index: number, sportKey: string): GearPredicateRow {
  return {
    id: `default-${Date.now()}-${index}`,
    sportKey,
    modifiers: Object.fromEntries(GEAR_DEFAULT_MODIFIER_KEYS.map(key => [key, 'any'])),
  }
}

function modifierChoice(value: boolean | undefined): ModifierChoice {
  if (value === true) return 'true'
  if (value === false) return 'false'
  return 'any'
}

function sportTupleKey(sportType: string, subType?: string | null): string {
  return subType ? `${sportType}:${subType}` : sportType
}

function splitSportTupleKey(key: string): { sportType: string; subType?: string } {
  const separator = key.indexOf(':')
  if (separator < 0) return { sportType: key }
  const sportType = key.slice(0, separator)
  const subType = key.slice(separator + 1)
  return subType ? { sportType, subType } : { sportType }
}

function predicatesFromRows(rows: GearPredicateRow[]): GearDefaultSportPredicate[] {
  const predicates: GearDefaultSportPredicate[] = []
  const seen = new Set<string>()
  for (const row of rows) {
    const predicate = predicateFromRow(row)
    if (!predicate) continue
    const key = stablePredicateKey(predicate)
    if (seen.has(key)) continue
    seen.add(key)
    predicates.push(predicate)
  }
  return predicates
}

function duplicatePredicateRowIds(rows: GearPredicateRow[]): Set<string> {
  const firstByKey = new Map<string, string>()
  const duplicates = new Set<string>()
  for (const row of rows) {
    const predicate = predicateFromRow(row)
    if (!predicate) continue
    const key = stablePredicateKey(predicate)
    const first = firstByKey.get(key)
    if (first) {
      duplicates.add(first)
      duplicates.add(row.id)
    } else {
      firstByKey.set(key, row.id)
    }
  }
  return duplicates
}

function predicateFromRow(row: GearPredicateRow): GearDefaultSportPredicate | null {
  const tuple = splitSportTupleKey(row.sportKey)
  if (!tuple.sportType) return null
  const predicate: GearDefaultSportPredicate = { sport_type: tuple.sportType }
  if (tuple.subType) predicate.sub_type = tuple.subType
  const modifiers = modifiersFromRow(row)
  if (modifiers) predicate.modifiers = modifiers
  return predicate
}

function modifiersFromRow(row: GearPredicateRow): GearDefaultModifiers | null {
  const modifiers: GearDefaultModifiers = {}
  for (const key of GEAR_DEFAULT_MODIFIER_KEYS) {
    assignModifier(modifiers, key as keyof GearDefaultModifiers, row.modifiers[key] ?? 'any')
  }
  return Object.keys(modifiers).length > 0 ? modifiers : null
}

function assignModifier(modifiers: GearDefaultModifiers, key: keyof GearDefaultModifiers, value: ModifierChoice) {
  if (value === 'true') modifiers[key] = true
  if (value === 'false') modifiers[key] = false
}

function stablePredicateKey(predicate: GearDefaultSportPredicate): string {
  const modifiers = predicate.modifiers ?? {}
  const keyParts = GEAR_DEFAULT_MODIFIER_KEYS.map(key =>
    modifierKeyPart(key, modifiers[key as keyof GearDefaultModifiers]),
  )
  return [predicate.sport_type, predicate.sub_type ?? '', ...keyParts].join(':')
}

function modifierKeyPart(key: string, value: boolean | undefined): string {
  return value === undefined ? '' : `${key}=${value}`
}

function optionsIncludingCurrentRows(
  baseOptions: GearPredicateOption[],
  rows: GearPredicateRow[],
  language?: SupportedLanguage,
): GearPredicateOption[] {
  const options = [...baseOptions]
  const seen = new Set(options.map(option => option.value))
  for (const row of rows) {
    if (seen.has(row.sportKey)) continue
    const tuple = splitSportTupleKey(row.sportKey)
    options.push({ value: row.sportKey, label: sportDetailLabel(tuple.sportType, tuple.subType, language) })
    seen.add(row.sportKey)
  }
  return options
}
