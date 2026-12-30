import { useState, useMemo, useEffect, useImperativeHandle, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import type { GearComponent } from '@/api/types'
import { selectableSportTupleOptions, sportDetailLabel } from '@/lib/sportTaxonomy'
import { getActiveSchema, useGearSchemaQuery } from '@/lib/gearSchema'
import {
  gearSchemaLabel,
  gearTypeNamed,
  gearTypeOptionsForScope,
  gearTypeScope,
  schemaAttributeDefaults,
} from '@/lib/gearSchemaHelpers'
import { GEAR_CATEGORY_SCOPES, type GearTypeOption, type GearCategoryScope } from '@/lib/gearSchemaTypes'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import type { SupportedLanguage } from '@/i18n/languages'
import type { SportModifierKey } from '@/lib/sportModifiers'
import { deepEqual } from '@/lib/deepEqual'
import {
  analyzePredicateRows,
  predicateRowFromPredicate,
  sportTupleKey,
  splitSportTupleKey,
  type GearPredicateRow,
} from '../sportPredicateRows'
import {
  initialGearFormDraft,
  editableAttributes,
  gearFormPayload,
  newComponent,
  type GearFormProps,
  type GearFormDraft,
} from './gearFormModel'

const GEAR_DEFAULT_HIDDEN_DUPLICATE_SPORTS = new Set(['hang_gliding', 'sky_diving'])
interface GearPredicateOption {
  value: string
  label: string
}

export function useGearForm({
  gear,
  categoryScope,
  draft,
  draftRef,
  onSave,
  showComponents,
  catalogFor = schema => schema,
}: GearFormProps) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const { data: catalog, isLoading: isLoadingCatalog } = useGearSchemaQuery()
  const [state, setState] = useState<GearFormDraft>(() => draft ?? initialGearFormDraft(gear, categoryScope))
  const { name, type, customTypeLabel, defaultPredicateRows, attributeEdits, componentEdits, chosenCategory } = state
  const schema = catalogFor(catalog?.schema ?? getActiveSchema(), type)
  const sameType = gear?.type === type
  const scope = (gear ? categoryScope : chosenCategory) || gearTypeScope(schema, type, sameType ? gear?.scope : null)
  const allCategories = !gear && !chosenCategory
  const [typeSearch, setTypeSearch] = useState(0)
  const components = componentEdits ?? gear?.components ?? []
  useImperativeHandle(draftRef, () => ({ ...state }))
  function setField<K extends keyof GearFormDraft>(key: K, value: GearFormDraft[K]) {
    setState(prev => ({ ...prev, [key]: value }))
  }
  const attributesOf = (typeKey: string): Record<string, unknown> => ({
    ...(!gear ? schemaAttributeDefaults(schema.gearTypes, typeKey, catalog?.schema.gearAttributeDefaults) : {}),
    ...gear?.attributes,
    ...attributeEdits,
  })
  const attributes = attributesOf(type)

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
      setField('type', typeOptions[0].value)
    }
  }, [gear, isLoadingCatalog, chosenCategory, type, typeOptions])

  const named = (text: string) => gearTypeNamed(schema, text, allCategories ? undefined : scope, language)
  const chosenType = type || (named(customTypeLabel) ?? '')
  const customTypeHint = !chosenType ? customTypeLabel.trim() : ''
  const selectedSchemaType = schema.gearTypes.find(gt => gt.key === type)
  const showCustomSubType = type !== '' && (!selectedSchemaType || type === 'other')
  const selectedAttributes = editableAttributes(schema, type, attributes)
  const hasSlots = (showComponents?.(type) ?? true) && (selectedSchemaType?.slots?.length ?? 0) > 0

  const sportOptions = useMemo(
    () => optionsIncludingCurrentRows(baseSportOptions, defaultPredicateRows, language),
    [baseSportOptions, defaultPredicateRows, language],
  )
  const { predicates: defaultSportPredicates, duplicates: duplicateDefaultRowIds } = useMemo(
    () => analyzePredicateRows(defaultPredicateRows),
    [defaultPredicateRows],
  )
  const hasDuplicateDefaultPredicates = duplicateDefaultRowIds.size > 0

  function setAttribute(key: string, value: unknown) {
    setState(prev => ({ ...prev, attributeEdits: { ...prev.attributeEdits, [key]: value } }))
  }

  function setModifier(key: SportModifierKey, value: boolean) {
    setState(prev => ({ ...prev, modifiers: { ...prev.modifiers, [key]: value } }))
  }

  function handleComponentSave(data: Partial<GearComponent>, existingId?: string) {
    if (existingId) {
      const current = components.find(component => component.id === existingId)
      if (!current) return
      const updated = { ...current, ...data }
      if (!deepEqual(current, updated)) {
        setField(
          'componentEdits',
          components.map(component => (component.id === existingId ? updated : component)),
        )
      }
    } else {
      setField('componentEdits', [...components, newComponent(data, gear?.id ?? '')])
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
    setField('componentEdits', [...slotted, ...reorderedFree, ...freeById.values()])
  }

  function handleTypeChange(nextType: string) {
    setField('type', nextType)
    if (nextType) setField('customTypeLabel', '')
    if (type !== nextType && schema.gearTypes.some(gt => gt.key === nextType)) {
      setField('subType', '')
    }
  }

  function handleCategoryChange(next: GearCategoryScope | '') {
    setField('chosenCategory', next)
    // A type of another category would contradict the choice.
    if (next && type && !gearTypeOptionsForScope(schema, next, language).some(option => option.value === type)) {
      handleTypeChange('')
      setTypeSearch(count => count + 1)
    }
  }

  function addDefaultPredicate() {
    const sportKey = sportOptions[0]?.value ?? 'generic'
    setState(prev => ({
      ...prev,
      defaultPredicateRows: [
        ...prev.defaultPredicateRows,
        {
          ...predicateRowFromPredicate({ sport_type: '' }, `default-${Date.now()}-${prev.defaultPredicateRows.length}`),
          sportKey,
        },
      ],
    }))
  }

  function updateDefaultPredicate(index: number, patch: Partial<GearPredicateRow>) {
    setState(prev => ({
      ...prev,
      defaultPredicateRows: prev.defaultPredicateRows.map((row, rowIndex) =>
        rowIndex === index ? { ...row, ...patch } : row,
      ),
    }))
  }

  function removeDefaultPredicate(index: number) {
    setState(prev => ({
      ...prev,
      defaultPredicateRows: prev.defaultPredicateRows.filter((_, rowIndex) => rowIndex !== index),
    }))
  }

  function handleSubmit(e: FormEvent) {
    e.preventDefault()
    // A name typed in full is that type, also without picking it from the list.
    if (!name.trim() || (!chosenType && !customTypeHint) || hasDuplicateDefaultPredicates) return
    onSave(
      gearFormPayload(state, {
        gear,
        schema,
        scope,
        chosenType,
        showCustomSubType,
        hasSlots,
        attributes: attributesOf(chosenType),
        defaultSportPredicates,
      }),
    )
  }

  // In the order of the fields: existing equipment starts with its name, new equipment with its type.
  const missing = [
    !type && !customTypeLabel.trim() && t('gearPages.form.typeRequiredError'),
    !name.trim() && t('gearPages.form.nameRequiredError'),
  ]
  const problem =
    (gear ? [...missing].reverse() : missing).find(text => !!text) ||
    (hasDuplicateDefaultPredicates ? t('workshop.editor.errors.above') : undefined)

  return {
    state,
    setField,
    language,
    schema,
    scope,
    typeSearch,
    typeOptions,
    named,
    customTypeHint,
    showCustomSubType,
    selectedSchemaType,
    selectedAttributes,
    attributes,
    hasSlots,
    components,
    sportOptions,
    duplicateDefaultRowIds,
    problem,
    setAttribute,
    setModifier,
    handleTypeChange,
    handleCategoryChange,
    handleComponentSave,
    handleFreeComponentReorder,
    addDefaultPredicate,
    updateDefaultPredicate,
    removeDefaultPredicate,
    handleSubmit,
  }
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
