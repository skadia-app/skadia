import { DictationTextarea } from '@/components/dictation/DictationTextarea'
import { useTranslation } from 'react-i18next'
import { GEAR_CATEGORY_SCOPES, gearCategoryLabel, type GearCategoryScope } from '@/lib/gearSchemaTypes'
import { useUser } from '@/providers/UserProvider'
import { weightLabel } from '@/lib/technicalUnits'
import ComponentSlotList from './gear/ComponentSlotList'
import WeightInput from './gear/inputs/WeightInput'
import { fieldClass, inputClass, mutedClass, FormActions } from './gear/workshop/controls'
import { useGearForm } from './gear/form/useGearForm'
import type { GearFormProps } from './gear/form/gearFormModel'
import { GearTextField, GearDefaultSports, GearModifierToggles } from './gear/form/GearFormFields'
import GearTypeSelect from './gear/form/GearTypeSelect'
import GearAttributeFields from './gear/form/GearAttributeFields'

export type { GearFormDraft } from './gear/form/gearFormModel'

export default function GearForm(props: GearFormProps) {
  const { gear, onCancel, isSaving, submitLabel, renderStart, renderExtras } = props
  const { t } = useTranslation()
  const { units } = useUser()
  const form = useGearForm(props)
  const fields = form.state

  const nameField = (
    <GearTextField
      label={t('gearPages.form.nameRequired')}
      id="gear-name"
      type="text"
      value={fields.name}
      onChange={value => form.setField('name', value)}
      required
      placeholder={t(`gearPages.form.placeholders.name.${form.scope}`)}
    />
  )

  return (
    <form onSubmit={form.handleSubmit} className="space-y-4">
      {gear && nameField}

      {!gear && (
        <div className={fieldClass}>
          <label htmlFor="gear-category">{t('gearPages.form.category')}</label>
          <select
            id="gear-category"
            value={fields.chosenCategory || (fields.type ? form.scope : '')}
            onChange={e => form.handleCategoryChange(e.target.value as GearCategoryScope | '')}
            required
            className={inputClass}
          >
            <option value="">{t('gearPages.form.chooseCategory')}</option>
            {GEAR_CATEGORY_SCOPES.map(category => (
              <option key={category} value={category}>
                {gearCategoryLabel(category, form.language)}
              </option>
            ))}
          </select>
        </div>
      )}

      {/* Type — schema-driven searchable combobox */}
      <GearTypeSelect
        key={form.typeSearch}
        label={t('gearPages.form.type')}
        value={fields.type}
        options={form.typeOptions}
        placeholder={t('gearPages.form.searchType')}
        listboxLabel={t('gearPages.form.typeSuggestions')}
        onChange={form.handleTypeChange}
        onCustomValueChange={value => form.setField('customTypeLabel', value)}
        named={form.named}
      />
      {form.customTypeHint && (
        <p className={mutedClass}>{t('gearPages.form.customTypeHint', { value: form.customTypeHint })}</p>
      )}

      {/* Custom sub-type for schema-unknown types */}
      {form.showCustomSubType && (
        <GearTextField
          label={t('gearPages.form.subType')}
          id="gear-sub-type"
          type="text"
          value={fields.subType}
          onChange={value => form.setField('subType', value)}
          placeholder={t(`gearPages.form.placeholders.subType.${form.scope}`)}
        />
      )}

      {!gear && nameField}

      {renderStart?.(fields.type)}

      {form.scope === 'bike' && <GearModifierToggles values={fields.modifiers} onChange={form.setModifier} />}

      {/* Brand & Model */}
      <div className="grid grid-cols-2 gap-4">
        <GearTextField
          label={t('gearPages.form.brand')}
          id="gear-brand"
          type="text"
          value={fields.brand}
          onChange={value => form.setField('brand', value)}
        />
        <GearTextField
          label={t('gearPages.form.model')}
          id="gear-model"
          type="text"
          value={fields.model}
          onChange={value => form.setField('model', value)}
        />
      </div>

      {/* Purchased at & Weight */}
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <GearTextField
          label={t('gearPages.form.purchaseDate')}
          id="gear-purchased-at"
          type="date"
          value={fields.purchasedAt}
          onChange={value => form.setField('purchasedAt', value)}
        />
        <div className={fieldClass}>
          <label htmlFor="gear-weight">{weightLabel(units, t)}</label>
          <WeightInput
            id="gear-weight"
            value={fields.weightG}
            onChange={value => form.setField('weightG', value)}
            className={inputClass}
            placeholder={units === 'metric' ? t(`gearPages.form.placeholders.weight.${form.scope}`) : undefined}
          />
        </div>
      </div>

      {/* Schema-driven attribute fields (top-level, always inline) */}
      {form.selectedAttributes.length > 0 && (
        <GearAttributeFields
          schema={form.schema}
          language={form.language}
          attributes={form.selectedAttributes}
          values={form.attributes}
          recommended={form.selectedSchemaType?.recommended?.attributes}
          onChange={form.setAttribute}
        />
      )}

      {/* Slot-aware component list — only for gear types that define slots (e.g. bikes) */}
      {form.hasSlots && form.selectedSchemaType && (
        <div className="space-y-2">
          <p className="text-sm font-medium">{t('gearPages.components.title')}</p>
          <ComponentSlotList
            gearType={form.selectedSchemaType}
            schema={form.schema}
            components={form.components}
            gearAttributes={form.attributes}
            onComponentSave={form.handleComponentSave}
            onFreeComponentReorder={form.handleFreeComponentReorder}
          />
        </div>
      )}

      <GearDefaultSports
        rows={fields.defaultPredicateRows}
        duplicates={form.duplicateDefaultRowIds}
        options={form.sportOptions}
        onUpdate={form.updateDefaultPredicate}
        onRemove={form.removeDefaultPredicate}
        onAdd={form.addDefaultPredicate}
      />

      {/* Notes */}
      <div className={fieldClass}>
        <label htmlFor="gear-notes">{t('gearPages.form.notes')}</label>
        <DictationTextarea
          id="gear-notes"
          value={fields.notes}
          onChange={e => form.setField('notes', e.target.value)}
          rows={3}
          className={`${inputClass} resize-none`}
        />
      </div>

      {renderExtras?.(fields.type)}

      {/* Actions */}
      <FormActions
        problem={form.problem}
        busy={isSaving && t('gearPages.actions.saving')}
        label={submitLabel ?? t('gearPages.actions.save')}
        onClose={onCancel}
      />
    </form>
  )
}
