import type { TFunction } from 'i18next'
import type { SupportedLanguage } from '@/i18n/languages'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearSchemaLabel, optionSetOptions } from '@/lib/gearSchemaHelpers'
import type { Attribute, OptionValue } from '@/lib/generatedGearSchema'
import { technicalNumber, unitLabel } from '@/lib/technicalUnits'
import type { WorkshopRow } from '@/api/workshop'
import { technicalFields, withSerial } from './editor/catalog'
import { identityCodeKeys, identityCodeLabels, identityCodeText, isIdentityCodeKey } from './identityCodes'

export interface PartFieldValue {
  key: string
  label: string
  value: string
}

type OptionLookup = (optionSetKey: string) => readonly OptionValue[]

/** Readable text of one field value, with option labels, units and numbers in the notation of the language. */
export function fieldValueText(
  value: unknown,
  field: Attribute | undefined,
  options: OptionLookup,
  t: TFunction,
  language: SupportedLanguage,
): string {
  if (value == null || value === '') return ''
  if (typeof value === 'boolean') return t(value ? 'gearPages.form.yes' : 'gearPages.form.no')
  if (typeof value === 'number') {
    // Older entries hold only the number, in the first unit of the field.
    const unit = field?.valueType === 'unit_number' ? field.allowedUnits?.[0] : undefined
    return withUnit(technicalNumber(value, language), unit, t)
  }
  if (Array.isArray(value))
    return value
      .map(item => fieldValueText(item, field, options, t, language))
      .filter(Boolean)
      .join(', ')
  if (typeof value === 'object') {
    if ('value' in value && 'unit' in value)
      return withUnit(
        fieldValueText(value.value, undefined, options, t, language),
        value.unit == null ? undefined : String(value.unit),
        t,
      )
    return Object.entries(value)
      .map(([key, item]) => {
        const child = field?.subfields?.find(sub => sub.key === key)
        const text = fieldValueText(item, child, options, t, language)
        return text && [child ? gearSchemaLabel(child, language) : key, text].join(' ')
      })
      .filter(Boolean)
      .join(', ')
  }
  const option = field?.optionSetKey ? options(field.optionSetKey).find(item => item.key === value) : undefined
  return option ? gearSchemaLabel(option, language) : String(value)
}

/** A value followed by its readable unit; an empty value stays empty. */
export function withUnit(text: string, unit: string | undefined, t: TFunction): string {
  return text && unit ? `${text} ${unitLabel(unit, t)}` : text
}

/** Readable text of a stored value of a part, whose recorded options come first. */
function fieldText(
  schema: EffectiveGearSchema,
  row: WorkshopRow,
  field: Attribute | undefined,
  value: unknown,
  t: TFunction,
  language: SupportedLanguage,
): string {
  const options = (key: string) => row.identity?.optionSets?.[key]?.options ?? optionSetOptions(schema, key)
  return fieldValueText(value, field, options, t, language)
}

/** Technical fields and own fields of a part that carry a value. */
export function partFieldValues(
  schema: EffectiveGearSchema,
  row: WorkshopRow,
  t: TFunction,
  language: SupportedLanguage,
): PartFieldValue[] {
  const attributes = row.identity?.attributes ?? row.attributes ?? {}
  const frozen = row.identity?.fields
  // Frozen definitions describe the part as recorded; the catalog is the fallback
  // for rows without them (and may still be loading, without attributes).
  const fields: Attribute[] = frozen
    ? Object.values(frozen)
    : schema.attributes
      ? technicalFields(schema, { typeKey: row.typeKey, attributes })
      : []
  const result: PartFieldValue[] = identityCodeKeys.flatMap(key => {
    const value = identityCodeText(attributes, key)
    return value ? [{ key, label: t(identityCodeLabels[key]), value }] : []
  })
  const serial = withSerial({ ...row, attributes, serialNumber: row.identity?.serialNumber }).serialNumber
  if (serial) result.push({ key: 'serial_number', label: t('gearPages.components.serialNumber'), value: serial })
  const seen = new Set<string>()
  for (const field of fields) {
    if (field.key === 'serial_number' || isIdentityCodeKey(field.key) || seen.has(field.key)) continue
    seen.add(field.key)
    const value = fieldText(schema, row, field, attributes[field.key], t, language)
    if (value) result.push({ key: field.key, label: gearSchemaLabel(field, language), value })
  }
  for (const field of row.identity?.freeFields ?? []) {
    const value = fieldText(schema, row, undefined, field.value, t, language)
    if (field.label && value) result.push({ key: field.key, label: field.label, value: withUnit(value, field.unit, t) })
  }
  return result
}

export interface AssemblySetup {
  key: string
  label: string
  value: string
  /** The part that currently fills the slot group the setting chooses. */
  part?: WorkshopRow
}

/**
 * Settings of an assembly that choose between alternative slots, such as how a
 * wheel holds air, with the part mounted in the chosen slot.
 */
export function assemblySetups(
  schema: EffectiveGearSchema,
  assembly: WorkshopRow,
  children: readonly WorkshopRow[],
  t: TFunction,
  language: SupportedLanguage,
): AssemblySetup[] {
  const slots = assembly.identity?.definition.template?.slots ?? []
  const result: AssemblySetup[] = []
  const seen = new Set<string>()
  for (const slot of slots) {
    if (!slot.alternative) continue
    for (const condition of slot.when ?? []) {
      if (seen.has(condition.ref)) continue
      const current = assembly.identity?.definition.options?.[condition.ref] ?? assembly.attributes?.[condition.ref]
      if (typeof current !== 'string' || !current) continue
      seen.add(condition.ref)
      const field =
        assembly.identity?.fields?.[condition.ref] ?? schema.attributes?.find(item => item.key === condition.ref)
      const group = new Set(slots.filter(item => item.alternative === slot.alternative).map(item => item.key))
      result.push({
        key: condition.ref,
        label: field ? gearSchemaLabel(field, language) : condition.ref,
        value: fieldText(schema, assembly, field, current, t, language),
        part: children.find(child => child.at.slot && group.has(child.at.slot)),
      })
    }
  }
  return result
}
