import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import type { GeoCatalogEntry, GeoArea } from '@/api/geodata'
import type { AreaDialogProps, AddTab } from './AreaDialog'
import type { useAreaDialogPlan } from './useAreaDialogPlan'
import PlanPreview from './PlanPreview'
import { regionName, offlineUnavailableText } from './geodataLabels'

interface Props {
  preview: ReturnType<typeof useAreaDialogPlan>
  titleId: string
  mode: AreaDialogProps['mode']
  tab: AddTab
  area?: GeoArea
  hasOSM: boolean
  errorText: (error: unknown) => string
  areaLabel: (id: string) => string
  catalogEntry: (id: string) => GeoCatalogEntry | undefined
  ignoreDisk: boolean
  setIgnoreDisk: (value: boolean) => void
  requiresUpdate: boolean
  updateAction: string | undefined
  needsLegacyConfirm: boolean
  confirmLegacy: boolean
  setConfirmLegacy: (value: boolean) => void
  unavailableWarning: ReturnType<typeof useAreaDialogPlan>['planWarnings'][number] | undefined
}

export function AreaPlanSection(props: Props) {
  const { t } = useTranslation()
  const legacyConfirmId = useId()
  const offlineUnavailable = props.unavailableWarning !== undefined
  const { planNeeded, plan, planPending, planQuery, planCurrent } = props.preview
  return (
    <section aria-labelledby={`${props.titleId}-plan`} className="rounded-lg bg-neutral-50 dark:bg-neutral-800/40 p-3">
      <h3 id={`${props.titleId}-plan`} className="text-sm font-medium text-neutral-800 dark:text-neutral-200 mb-1.5">
        {t('geodata.plan.title')}
      </h3>
      {planNeeded ? (
        <PlanPreview
          plan={plan}
          loading={planPending}
          error={planQuery.isError ? planQuery.error : undefined}
          errorText={props.errorText}
          areaLabel={props.areaLabel}
          sourceName={src => regionName(props.catalogEntry(src.id) ?? { id: src.id, label: src.label })}
          ignoreDisk={props.ignoreDisk}
          onIgnoreDiskChange={props.setIgnoreDisk}
        />
      ) : (
        <p className="text-xs text-neutral-500 dark:text-neutral-400">
          {props.mode === 'add'
            ? props.tab === 'bbox'
              ? t('geodata.dialog.chooseSection')
              : t('geodata.dialog.chooseRegion')
            : t('geodata.plan.noWork')}
        </p>
      )}
      {props.requiresUpdate && (
        <p role="alert" className="mt-2 text-xs text-amber-700 dark:text-amber-400">
          {props.updateAction
            ? t('geodata.plan.pendingUpdate', { action: props.updateAction })
            : t('geodata.plan.updateUnavailable')}
        </p>
      )}
      {props.mode === 'edit' &&
        props.updateAction &&
        props.hasOSM &&
        props.area?.features.includes('osm_data') &&
        planCurrent &&
        plan?.areas.some(
          a => a.sources?.some(src => src.state === 'present') && !a.steps.some(step => step.step === 'source_fetch'),
        ) && (
          <p className="mt-1 text-xs text-neutral-600 dark:text-neutral-300">
            {t('geodata.plan.separateUpdate', {
              action: props.updateAction,
            })}
          </p>
        )}
      {props.needsLegacyConfirm && (
        <div className="flex items-start gap-2 pt-2">
          <input
            id={legacyConfirmId}
            type="checkbox"
            className="mt-0.5 accent-accent-DEFAULT"
            checked={props.confirmLegacy}
            disabled={offlineUnavailable}
            onChange={e => props.setConfirmLegacy(e.target.checked)}
          />
          <label htmlFor={legacyConfirmId} className="text-xs text-neutral-700 dark:text-neutral-300">
            {t('geodata.offline.legacyConfirm')}
            {offlineUnavailable && (
              <span className="block text-neutral-500 dark:text-neutral-400">
                {t('geodata.offline.legacyConfirmBlocked', {
                  reason: offlineUnavailableText(props.unavailableWarning?.params?.reason),
                })}
              </span>
            )}
          </label>
        </div>
      )}
    </section>
  )
}
