import { useTranslation } from 'react-i18next'
import type { RuleCondition } from '@/api/types'
import { sportLabel } from '@/lib/sportTaxonomy'
import { ruleModifierControlsForTuple } from '@/lib/ruleSportProjection'
import { modifierLabel } from '@/lib/sportModifiers'
import { currentLanguage, inputClass, operatorLabel, findFieldDef } from './catalog'
import {
  type SportTupleListRow,
  type RuleTupleModifierKey,
  type ModifierChoice,
  firstSelectableSubType,
  ruleTupleSubTypeOptions,
  ruleTupleHasParentOption,
  RULE_TUPLE_SPORT_OPTIONS,
  sportTupleRowsFromConditions,
  replaceSportTupleConditions,
  sanitizeTupleRow,
  tupleModifierChoice,
  patchTupleModifier,
} from './sport'
export function SportTupleListConditionControl({
  conditions,
  onChange,
  onRemove,
}: {
  conditions: RuleCondition[]
  onChange: (conditions: RuleCondition[]) => void
  onRemove: () => void
}) {
  const { t, i18n } = useTranslation()
  const language = currentLanguage(i18n.language)
  const rows = sportTupleRowsFromConditions(conditions)

  function updateRows(nextRows: SportTupleListRow[]) {
    onChange(replaceSportTupleConditions(conditions, nextRows))
  }

  function patchRow(index: number, patch: Partial<SportTupleListRow>, changedTuple = false) {
    const current = rows[index] ?? { sport_type: RULE_TUPLE_SPORT_OPTIONS[0]?.value ?? 'running' }
    let next = { ...current, ...patch }
    if (changedTuple) next = sanitizeTupleRow(next, 'condition')
    updateRows(rows.map((row, i) => (i === index ? next : row)))
  }

  function addRow() {
    updateRows([...rows, { sport_type: RULE_TUPLE_SPORT_OPTIONS[0]?.value ?? 'running' }])
  }

  function removeRow(index: number) {
    const nextRows = rows.filter((_, i) => i !== index)
    if (nextRows.length === 0) {
      onRemove()
      return
    }
    updateRows(nextRows)
  }

  return (
    <div className="space-y-2">
      <select
        className={inputClass}
        value={conditions.find(c => c.field === 'sport_tuple')?.op ?? 'in'}
        onChange={event =>
          onChange(
            replaceSportTupleConditions(conditions, rows).map(c =>
              c.field === 'sport_tuple' ? { ...c, op: event.target.value } : c,
            ),
          )
        }
      >
        {findFieldDef('sport_tuple')?.operators.map(op => (
          <option key={op} value={op}>
            {operatorLabel(op, t)}
          </option>
        ))}
      </select>
      {rows.map((row, index) => {
        const subTypes = ruleTupleSubTypeOptions(row.sport_type)
        const controls = ruleModifierControlsForTuple(row.sport_type, row.sub_type ?? '')
        return (
          <div key={index} className="flex items-end gap-2 flex-wrap">
            <label className="text-xs text-neutral-500 dark:text-neutral-400 w-44">
              <span className="block mb-1">{t('ruleEditor.conditionControls.sportType')}</span>
              <select
                aria-label={t('ruleEditor.conditionControls.sportType')}
                value={row.sport_type}
                onChange={e => {
                  const sportType = e.target.value
                  patchRow(
                    index,
                    { sport_type: sportType, sub_type: firstSelectableSubType(sportType) || undefined },
                    true,
                  )
                }}
                className={inputClass + ' w-full'}
              >
                {!RULE_TUPLE_SPORT_OPTIONS.some(s => s.value === row.sport_type) && (
                  <option value={row.sport_type}>{t('ruleEditor.unlisted', { value: row.sport_type })}</option>
                )}
                {RULE_TUPLE_SPORT_OPTIONS.map(s => (
                  <option key={s.value} value={s.value}>
                    {sportLabel(s.value, null, { language })}
                  </option>
                ))}
              </select>
            </label>
            <label className="text-xs text-neutral-500 dark:text-neutral-400 w-40">
              <span className="block mb-1">{t('ruleEditor.conditionControls.subSportType')}</span>
              <select
                aria-label={t('ruleEditor.conditionControls.subSportType')}
                value={row.sub_type ?? ''}
                onChange={e => patchRow(index, { sub_type: e.target.value || undefined }, true)}
                className={inputClass + ' w-full'}
              >
                {ruleTupleHasParentOption(row.sport_type) && <option value="">{t('ruleEditor.choices.any')}</option>}
                {row.sub_type && !subTypes.some(s => s.subType === row.sub_type) && (
                  <option value={row.sub_type}>{t('ruleEditor.unlisted', { value: row.sub_type })}</option>
                )}
                {subTypes.map(s => (
                  <option key={s.subType} value={s.subType}>
                    {sportLabel(s.sportType, s.subType, { language })}
                  </option>
                ))}
              </select>
            </label>
            {controls.map(control => {
              const key = control.key as RuleTupleModifierKey
              const hasStoredValue = row[key] !== undefined
              const label = modifierLabel(key, language)
              if (!control.conditionApplicable && !(hasStoredValue && control.renderExisting)) return null
              return (
                <label key={control.key} className="text-xs text-neutral-500 dark:text-neutral-400 w-32">
                  <span className="block mb-1">{label}</span>
                  <select
                    aria-label={label}
                    value={tupleModifierChoice(row, key)}
                    disabled={!control.conditionApplicable}
                    onChange={e => patchRow(index, patchTupleModifier(row, key, e.target.value as ModifierChoice))}
                    className={inputClass + ' w-full'}
                  >
                    <option value="">{t('ruleEditor.choices.any')}</option>
                    <option value="true">{t('ruleEditor.choices.yes')}</option>
                    <option value="false">{t('ruleEditor.choices.no')}</option>
                  </select>
                </label>
              )
            })}
            <button
              type="button"
              aria-label={t('ruleEditor.conditionControls.removeCondition')}
              onClick={() => removeRow(index)}
              className="text-neutral-400 hover:text-rose-500 transition-colors flex-shrink-0 cursor-pointer mb-2"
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
      })}
      <button
        type="button"
        onClick={addRow}
        className="text-xs text-accent-DEFAULT hover:text-accent-600 cursor-pointer"
      >
        {t('ruleEditor.conditionControls.addSportType')}
      </button>
    </div>
  )
}
