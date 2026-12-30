import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import type { Attribute, GearSchema, RecommendedAttribute } from '@/lib/gearSchema'
import type { supportedLanguageFrom } from '@/i18n/localizedString'
import { gearSchemaLabel, optionSetOptions } from '@/lib/gearSchemaHelpers'
import { isAttributeVisible, type EvalContext } from '@/lib/gearConditionEval'
import RecursiveSubfieldRenderer from '../RecursiveSubfieldRenderer'
import SearchableEnumInput from '../inputs/SearchableEnumInput'
import { fieldClass, inputClass } from '../workshop/controls'
import { MULLET_WHEEL_PAIR } from './gearFormModel'

interface GearAttributeFieldsProps {
  schema: GearSchema
  language: ReturnType<typeof supportedLanguageFrom>
  attributes: Attribute[]
  values: Record<string, unknown>
  recommended?: RecommendedAttribute[]
  onChange: (key: string, value: unknown) => void
}

interface AttributeRow {
  key: string
  kind: 'plain' | 'mullet' | 'kombi'
  fields: Attribute[]
}

/** Resolve visibility and paired layouts once, then render every input through the same path. */
function attributeRows(attributes: Attribute[], values: Record<string, unknown>): AttributeRow[] {
  const evalCtx: EvalContext = { self: values, gear: values }
  const visible = (attr: Attribute) => isAttributeVisible(attr, evalCtx, { mode: 'same_item' })
  const mulletEnabled = values[MULLET_WHEEL_PAIR.unified] === 'mullet'
  const groups = new Map<string, Attribute[]>()
  for (const attr of attributes) {
    if (!attr.kombiGroup) continue
    const group = groups.get(attr.kombiGroup)
    if (group) group.push(attr)
    else groups.set(attr.kombiGroup, [attr])
  }
  const rendered = new Set<string>()
  const plain = (attr: Attribute): AttributeRow => ({ key: attr.key, kind: 'plain', fields: [attr] })
  return attributes.flatMap((attr): AttributeRow[] => {
    if (
      attr.key === MULLET_WHEEL_PAIR.rear ||
      (attr.key === MULLET_WHEEL_PAIR.front && !mulletEnabled) ||
      !visible(attr)
    )
      return []
    if (attr.key === MULLET_WHEEL_PAIR.front) {
      const rear = attributes.find(candidate => candidate.key === MULLET_WHEEL_PAIR.rear)
      return [{ key: 'mullet-pickers', kind: 'mullet', fields: rear ? [attr, rear] : [attr] }]
    }
    if (!attr.kombiGroup) return [plain(attr)]
    if (rendered.has(attr.kombiGroup)) return []
    rendered.add(attr.kombiGroup)
    const fields = (groups.get(attr.kombiGroup) ?? []).filter(visible)
    if (fields.length === 2) return [{ key: `kombi-${attr.kombiGroup}`, kind: 'kombi', fields }]
    console.warn(
      `kombi_group "${attr.kombiGroup}" has ${fields.length} visible members; expected 2. Rendering as plain fields.`,
    )
    return fields.map(plain)
  })
}

export default function GearAttributeFields({
  schema,
  language,
  attributes,
  values,
  recommended,
  onChange,
}: GearAttributeFieldsProps) {
  const { t } = useTranslation()
  const rows = attributeRows(attributes, values)
  const recommendedMap = new Map(recommended?.filter(item => item.values?.length).map(item => [item.key, item.values]))
  const input = (attr: Attribute) => (
    <GearAttributeInput
      key={attr.key}
      schema={schema}
      language={language}
      attr={attr}
      values={values}
      recommendedValues={recommendedMap.get(attr.key)}
      onChange={onChange}
    />
  )
  if (!rows.length) return null
  return (
    <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
      {rows.map(row => {
        if (row.kind === 'plain') return input(row.fields[0])
        const inputs = row.fields.map(input)
        if (row.kind === 'mullet')
          return (
            <div key={row.key} className="col-span-full grid grid-cols-2 gap-4">
              {inputs}
            </div>
          )
        const [a, b] = row.fields.map(attr => values[attr.key])
        const readout = a && b ? `${String(a)}×${String(b)} mm` : null
        return (
          <div key={row.key} className="col-span-full space-y-1">
            <div className="grid grid-cols-2 gap-4">{inputs}</div>
            {readout && (
              <p className="text-xs text-neutral-500 dark:text-neutral-400">
                {t('gearPages.form.installationLength')}:{' '}
                <span className="font-medium text-neutral-700 dark:text-neutral-300">{readout}</span>
              </p>
            )}
          </div>
        )
      })}
    </div>
  )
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

  const inputOptions = useMemo(() => {
    if (!recommendedValues?.length) return opts
    const recommendedSet = new Set(recommendedValues.map(String))
    const first = []
    const rest = []
    for (const option of opts) {
      if (recommendedSet.has(option.key))
        first.push({
          ...option,
          displayLabel: t('gearPages.form.recommendedOption', {
            label: gearSchemaLabel(option, language),
          }),
        })
      else rest.push(option)
    }
    return [...first, ...rest]
  }, [opts, recommendedValues, language, t])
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
