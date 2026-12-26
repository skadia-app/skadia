import { TemplateEditor } from './TemplateEditor'
import type { TFunction } from 'i18next'
import type { UserTaskSchedule } from '@/api/tasks'
import { scheduleName, scheduleSummary } from '@/lib/ruleSchedules'
import { canonicalUuid, sameId } from '@/lib/uuid'
import { displayTagName } from '@/lib/i18nDisplay'
import type { AutomationRule, Gear } from '@/api/types'
import type { SupportedLanguage } from '@/i18n/languages'
import { normalizeSportTuple, sportLabel } from '@/lib/sportTaxonomy'
import { ruleModifierControlsForTuple } from '@/lib/ruleSportProjection'
import { modifierActionParam, modifierLabel } from '@/lib/sportModifiers'
import { COUNTING_AREAS } from '@/lib/ruleCatalog.generated'
import { editableFieldColumns, isCountingArea } from './counting'
import { inputClass, optionLabel, findFieldDef, TRIGGER_LABEL_KEYS, actionAllowed } from './catalog'
import { modifierValue, resolveTagSelection, type RuleTag } from './normalize'
import {
  type RuleTupleModifierKey,
  type ModifierChoice,
  firstSelectableSubType,
  ruleTupleSubTypeOptions,
  ruleTupleHasParentOption,
  RULE_TUPLE_SPORT_OPTIONS,
  ACTION_MODIFIER_PARAM_BY_KEY,
  modifierKeyForAction,
  modifierChoiceFromActionParams,
  patchActionModifier,
  sanitizeSportActionParams,
} from './sport'
/**
 * Schedule select of the "start task" action. A schedule that is no longer on
 * the list (deleted, or from another account after an import) stays selected
 * and is marked, so the action is not silently dropped on save.
 */
function RunTaskParams({
  params,
  schedules,
  unusableSchedules,
  schedulesLoaded,
  triggerEvent,
  onChange,
  t,
}: {
  params: Record<string, any>
  schedules: UserTaskSchedule[]
  unusableSchedules: UserTaskSchedule[]
  schedulesLoaded: boolean
  triggerEvent: AutomationRule['trigger_event']
  onChange: (params: Record<string, any>) => void
  t: TFunction
}) {
  const scheduleId = typeof params.schedule_id === 'string' ? params.schedule_id : ''
  const selected = schedules.find(s => sameId(s.id, scheduleId))
  // A stored reference to a schedule a rule cannot start (one-off, event-driven,
  // retired) stays selected and is marked, like one that is gone.
  const unusable = selected ? undefined : unusableSchedules.find(s => sameId(s.id, scheduleId))
  const missing = schedulesLoaded && scheduleId !== '' && !selected && !unusable
  const firesOnTrigger = actionAllowed('run_task', triggerEvent)
  return (
    <div className="flex-1 min-w-0 space-y-1">
      <select
        aria-label={t('ruleEditor.actionParams.runTaskSchedule')}
        aria-invalid={missing || !!unusable || undefined}
        value={selected?.id ?? scheduleId}
        onChange={e => onChange({ schedule_id: e.target.value })}
        className={`${inputClass} w-full ${missing || unusable ? 'border-amber-400 dark:border-amber-600' : ''}`}
      >
        <option value="">{t('ruleEditor.actionParams.chooseSchedule')}</option>
        {missing && <option value={scheduleId}>{t('ruleEditor.actionParams.scheduleMissingOption')}</option>}
        {unusable && (
          <option value={scheduleId}>
            {t('ruleEditor.actionParams.scheduleUnusableOption', { name: scheduleSummary(unusable) })}
          </option>
        )}
        {schedules.map(s => (
          <option key={s.id} value={s.id}>
            {s.enabled
              ? scheduleSummary(s)
              : t('ruleEditor.actionParams.scheduleDisabledOption', { name: scheduleSummary(s) })}
          </option>
        ))}
      </select>
      {missing && (
        <p role="alert" className="text-xs text-amber-700 dark:text-amber-400">
          {t('ruleEditor.actionParams.scheduleMissingWarning')}
        </p>
      )}
      {unusable && (
        <p role="alert" className="text-xs text-amber-700 dark:text-amber-400">
          {t('ruleEditor.actionParams.scheduleUnusableWarning', { name: scheduleName(unusable) })}
        </p>
      )}
      {schedulesLoaded && schedules.length === 0 && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400">
          {t('ruleEditor.actionParams.noSchedules', { page: t('workshopOperations.reprocess.title') })}
        </p>
      )}
      {selected && !selected.enabled && (
        <p className="text-xs text-amber-700 dark:text-amber-400">
          {t('ruleEditor.actionParams.scheduleDisabledWarning', { name: scheduleName(selected) })}
        </p>
      )}
      <p
        className={`text-xs ${firesOnTrigger ? 'text-neutral-500 dark:text-neutral-400' : 'text-amber-700 dark:text-amber-400'}`}
      >
        {firesOnTrigger
          ? t('ruleEditor.actionParams.runTaskHint')
          : t('ruleEditor.actionParams.runTaskNeverFires', {
              trigger: t(TRIGGER_LABEL_KEYS[triggerEvent]),
            })}
      </p>
    </div>
  )
}

export function ActionParams({
  action,
  params,
  gearList,
  tags,
  tagsLoaded,
  schedules,
  unusableSchedules,
  schedulesLoaded,
  triggerEvent,
  onChange,
  t,
  language,
}: {
  action: string
  params: Record<string, any>
  gearList: Gear[]
  tags: RuleTag[]
  tagsLoaded?: boolean
  schedules: UserTaskSchedule[]
  unusableSchedules: UserTaskSchedule[]
  schedulesLoaded: boolean
  triggerEvent: AutomationRule['trigger_event']
  onChange: (params: Record<string, any>) => void
  t: TFunction
  language: SupportedLanguage
}) {
  if (
    ['set_name', 'prepend_title', 'append_title', 'set_description'].includes(action) ||
    (action === 'notify' && triggerEvent !== 'on_gear_usage_update')
  ) {
    return <TemplateEditor action={action} params={params} triggerEvent={triggerEvent} onChange={onChange} />
  }
  if (action === 'notify' || action === 'webhook') {
    const key = action === 'notify' ? 'template' : 'url'
    const label = t(action === 'notify' ? 'ruleEditor.notification' : 'ruleEditor.webhookUrl')
    return (
      <input
        type={action === 'notify' ? 'text' : 'url'}
        aria-label={label}
        autoComplete="off"
        placeholder={label}
        className={inputClass + ' flex-1 min-w-40'}
        value={params[key] ?? ''}
        onChange={event => onChange({ [key]: event.target.value })}
      />
    )
  }
  if (action === 'set_field')
    return (
      <>
        <select
          className={inputClass}
          value={params.field ?? ''}
          onChange={e => onChange({ ...params, field: e.target.value })}
        >
          <option value="">{t('ruleEditor.conditionControls.choose')}</option>
          {params.field && !editableFieldColumns.includes(params.field) && (
            <option value={params.field}>{t('ruleEditor.unlisted', { value: params.field })}</option>
          )}
          {editableFieldColumns.map(field => (
            <option key={field} value={field}>
              {t(`automationRules.summary.fields.${field}`)}
            </option>
          ))}
        </select>
        <select
          className={inputClass}
          value={typeof params.value === 'boolean' ? String(params.value) : ''}
          onChange={e => onChange({ ...params, value: e.target.value === 'true' })}
        >
          <option value="" disabled>
            {t('ruleEditor.conditionControls.choose')}
          </option>
          <option value="true">{t('ruleEditor.choices.yes')}</option>
          <option value="false">{t('ruleEditor.choices.no')}</option>
        </select>
      </>
    )
  if (action === 'run_task') {
    return (
      <RunTaskParams
        params={params}
        schedules={schedules}
        unusableSchedules={unusableSchedules}
        schedulesLoaded={schedulesLoaded}
        triggerEvent={triggerEvent}
        onChange={onChange}
        t={t}
      />
    )
  }
  if (action === 'set_gear') {
    return (
      <select
        value={params.gear_id ?? ''}
        onChange={e => onChange({ gear_id: e.target.value })}
        className={inputClass + ' flex-1 min-w-0'}
      >
        <option value="">{t('ruleEditor.actionParams.chooseGear')}</option>

        {params.gear_id && !gearList.some(g => g.id === params.gear_id) && (
          <option value={params.gear_id}>
            {t('ruleEditor.conditionControls.unlistedGear', { id: params.gear_id })}
          </option>
        )}
        {gearList
          .filter(g => !g.is_retired)
          .map(g => (
            <option key={g.id} value={g.id}>
              {g.name}
            </option>
          ))}
      </select>
    )
  }
  if (action === 'add_tag' || action === 'remove_tag') {
    const { validTags, rawValue, matchedTag, missing, selectValue } = resolveTagSelection(
      tags,
      params.tag_id,
      tagsLoaded,
    )
    return (
      <div className="flex-1 min-w-0 space-y-1">
        <select
          aria-invalid={missing || undefined}
          value={selectValue}
          onChange={e => onChange({ tag_id: canonicalUuid(e.target.value) })}
          className={`${inputClass} w-full min-w-0 ${missing ? 'border-amber-400 dark:border-amber-600' : ''}`}
        >
          <option value="">{t('ruleEditor.actionParams.chooseTag')}</option>

          {rawValue && !matchedTag && (
            <option value={selectValue}>{t('ruleEditor.unlisted', { value: selectValue })}</option>
          )}
          {validTags.map(tag => (
            <option key={tag.id} value={canonicalUuid(tag.id)}>
              {displayTagName(tag, t)}
            </option>
          ))}
        </select>
        {missing && (
          <p role="alert" className="text-xs text-amber-700 dark:text-amber-300">
            {t('ruleEditor.conditionControls.tagMissingWarning')}
          </p>
        )}
      </div>
    )
  }
  if (action === 'set_visibility') {
    return (
      <select
        value={params.visibility ?? ''}
        onChange={e => onChange({ visibility: e.target.value })}
        className={inputClass + ' flex-1 min-w-0'}
      >
        <option value="">{t('ruleEditor.actionParams.chooseVisibility')}</option>

        {params.visibility && !findFieldDef('visibility')?.options.some(o => o.value === params.visibility) && (
          <option value={params.visibility}>{t('ruleEditor.unlisted', { value: params.visibility })}</option>
        )}
        {findFieldDef('visibility')?.options.map(option => (
          <option key={option.value} value={option.value}>
            {optionLabel('visibility', option, t, language)}
          </option>
        ))}
      </select>
    )
  }
  if (action === 'set_sport_type') {
    const tuple = normalizeSportTuple(
      String(params.sport_type ?? ''),
      params.sub_type == null ? null : String(params.sub_type),
    )
    const sportType = tuple.sportType
    const subType = tuple.subType && tuple.subType !== 'generic' ? tuple.subType : ''
    const subTypes = ruleTupleSubTypeOptions(sportType)
    const controls = ruleModifierControlsForTuple(sportType, subType)
    return (
      <div className="space-y-2 flex-1 min-w-0">
        <div className="flex items-end gap-2 flex-wrap">
          <label className="text-xs text-neutral-500 dark:text-neutral-400 flex-1 min-w-48">
            <span className="block mb-1">{t('ruleEditor.actionParams.setSportType')}</span>
            <select
              aria-label={t('ruleEditor.actionParams.setSportType')}
              value={sportType}
              onChange={e => {
                const nextSport = e.target.value
                onChange(
                  sanitizeSportActionParams({
                    ...params,
                    sport_type: nextSport,
                    sub_type: firstSelectableSubType(nextSport),
                  }),
                )
              }}
              className={inputClass + ' w-full'}
            >
              <option value="">{t('ruleEditor.actionParams.chooseSport')}</option>
              {sportType && !RULE_TUPLE_SPORT_OPTIONS.some(s => s.value === sportType) && (
                <option value={sportType}>{t('ruleEditor.unlisted', { value: sportType })}</option>
              )}
              {RULE_TUPLE_SPORT_OPTIONS.map(s => (
                <option key={s.value} value={s.value}>
                  {sportLabel(s.value, null, { language })}
                </option>
              ))}
            </select>
          </label>
          <label className="text-xs text-neutral-500 dark:text-neutral-400">
            <span className="block mb-1">{t('ruleEditor.actionParams.setSubSportType')}</span>
            <select
              aria-label={t('ruleEditor.actionParams.setSubSportType')}
              value={subType}
              onChange={e =>
                onChange(sanitizeSportActionParams({ ...params, sport_type: sportType, sub_type: e.target.value }))
              }
              className={inputClass + ' w-40'}
            >
              {ruleTupleHasParentOption(sportType) && (
                <option value="">{t('ruleEditor.actionParams.noSubSport')}</option>
              )}
              {subType && !subTypes.some(s => s.subType === subType) && (
                <option value={subType}>{t('ruleEditor.unlisted', { value: subType })}</option>
              )}
              {subTypes.map(s => (
                <option key={s.subType} value={s.subType}>
                  {sportLabel(s.sportType, s.subType, { language })}
                </option>
              ))}
            </select>
          </label>
        </div>
        <div className="flex items-end gap-2 flex-wrap">
          {controls.map(control => {
            const key = control.key as RuleTupleModifierKey
            const paramKey = ACTION_MODIFIER_PARAM_BY_KEY[key]
            const hasStoredValue = params[paramKey] !== undefined
            const label = modifierLabel(key, language)
            if (!control.actionApplicable && !(hasStoredValue && control.renderExisting)) return null
            return (
              <label key={control.key} className="text-xs text-neutral-500 dark:text-neutral-400">
                <span className="block mb-1">{t('ruleEditor.actionParams.setModifierLabel', { label })}</span>
                <select
                  aria-label={t('ruleEditor.actionParams.setModifierLabel', { label })}
                  value={modifierChoiceFromActionParams(params, sportType, subType, key)}
                  disabled={!control.actionApplicable}
                  onChange={e =>
                    onChange(
                      sanitizeSportActionParams({
                        ...patchActionModifier(params, key, e.target.value as ModifierChoice),
                        sport_type: sportType,
                        sub_type: subType,
                      }),
                    )
                  }
                  className={inputClass + ' w-36'}
                >
                  <option value="">{t('ruleEditor.choices.any')}</option>
                  <option value="true">{t('ruleEditor.choices.yes')}</option>
                  <option value="false">{t('ruleEditor.choices.no')}</option>
                </select>
              </label>
            )
          })}
        </div>
      </div>
    )
  }
  const modifierActionKey = modifierKeyForAction(action)
  if (modifierActionKey) {
    const label = modifierLabel(modifierActionKey, language)
    const paramKey = modifierActionParam(modifierActionKey)
    return (
      <select
        value={String(modifierValue(params, paramKey) ?? '')}
        onChange={e => onChange({ [paramKey]: e.target.value === 'true' })}
        className={inputClass + ' flex-1 min-w-0'}
      >
        <option value="" disabled>
          {t('ruleEditor.conditionControls.choose')}
        </option>
        <option value="true">{t('ruleEditor.actionParams.yesWithLabel', { label })}</option>
        <option value="false">{t('ruleEditor.actionParams.noWithoutLabel', { label })}</option>
      </select>
    )
  }
  if (action === 'set_intensity') {
    return (
      <select
        value={params.intensity ?? ''}
        onChange={e => onChange({ intensity: e.target.value })}
        className={inputClass + ' flex-1 min-w-0'}
      >
        <option value="">{t('ruleEditor.actionParams.chooseIntensity')}</option>

        {params.intensity && !findFieldDef('intensity')?.options.some(o => o.value === params.intensity) && (
          <option value={params.intensity}>{t('ruleEditor.unlisted', { value: params.intensity })}</option>
        )}
        {findFieldDef('intensity')?.options.map(option => (
          <option key={option.value} value={option.value}>
            {optionLabel('intensity', option, t, language)}
          </option>
        ))}
      </select>
    )
  }
  if (action === 'set_counting') {
    const areas: unknown[] = Array.isArray(params.areas) ? params.areas : []
    return (
      <div className="min-w-0 flex-1 basis-56 space-y-2">
        <select
          aria-label={t('automationRules.summary.actions.set_counting')}
          value={typeof params.counts === 'boolean' ? String(params.counts) : ''}
          onChange={e => onChange({ ...params, counts: e.target.value === 'true' })}
          className={inputClass + ' w-full'}
        >
          <option value="" disabled>
            {t('ruleEditor.conditionControls.choose')}
          </option>
          <option value="true">{t('counting.rule.counts')}</option>
          <option value="false">{t('counting.rule.excluded')}</option>
        </select>
        <fieldset className="min-w-0 text-sm">
          <legend className="mb-1 font-medium">{t('counting.rule.areas')}</legend>
          {areas.map(
            (value, index) =>
              !isCountingArea(value) && (
                <button
                  type="button"
                  className="block break-all text-amber-700 dark:text-amber-300 underline"
                  key={index}
                  onClick={() => onChange({ ...params, areas: areas.filter((_, i) => i !== index) })}
                >
                  {t('ruleEditor.removeUnlisted', { value: typeof value === 'string' ? value : t('common.unknown') })}
                </button>
              ),
          )}
          {COUNTING_AREAS.map(area => (
            <label key={area} className="flex items-center gap-2 py-1 cursor-pointer">
              <input
                type="checkbox"
                className="shrink-0 accent-accent-DEFAULT"
                checked={areas.includes(area)}
                onChange={e =>
                  onChange({
                    ...params,
                    areas: e.target.checked ? [...areas, area] : areas.filter(value => value !== area),
                  })
                }
              />
              {t(`counting.areas.${area}.label`)}
            </label>
          ))}
        </fieldset>
      </div>
    )
  }
  if (action === 'set_hide_map') {
    return (
      <div className="flex flex-col gap-1 flex-1 min-w-0">
        <select
          value={typeof params.value === 'boolean' ? String(params.value) : ''}
          onChange={e => onChange({ value: e.target.value === 'true' })}
          className={inputClass + ' w-full'}
        >
          <option value="" disabled>
            {t('ruleEditor.conditionControls.choose')}
          </option>
          <option value="true">{t('ruleEditor.actionParams.yesHideMap')}</option>
          <option value="false">{t('ruleEditor.actionParams.noShowMap')}</option>
        </select>
        <p className="text-xs text-amber-600 mt-1">{t('ruleEditor.actionParams.hideMapWarning')}</p>
      </div>
    )
  }
  return null
}
