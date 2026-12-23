import { ChevronLeft, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useWorkshop, type WorkshopFilters, type WorkshopQuery, type WorkshopRow } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { PartIcon } from './PartIcon'
import { careActions } from './careActions'
import type { CareEditor } from './maintenance/types'
import { assemblyTemplate, layoutOf } from './editor/catalog'
import { useCareSummary } from './careSummary'
import { PartMaintenance } from './PartMaintenance'
import { formatPartAge, partAgeBasis } from './partAge'
import { partDate } from './dates'
import {
  partPositionLabel,
  partStateLabel,
  partTypeLabel,
  type WorkshopPartChange,
  type WorkshopPartMaintenance,
} from './partPresentation'
import { secondaryClass } from './controls'
import type { WorkshopSelection } from './selection'
import { brandModelName } from './identityCodes'
import { confirmed } from './rows'
import { PartNumber } from './PartNumber'
import { ReadState } from './readState'
import { componentTypeMap } from '@/lib/gearSchemaHelpers'

export interface PartDetailProps {
  partId: string
  query: WorkshopFilters
  selection: WorkshopSelection
  onClose?: () => void
  onChange?: WorkshopPartChange
  maintenance?: WorkshopPartMaintenance
  equipmentNames?: ReadonlyMap<string, string>
  positionLabel?: (position: string) => string
  /** Opens a maintenance or measurement editor for this part. */
  onCare?: (editor: CareEditor) => void
  /** Parts of the page, used to name the assembly that holds the part. */
  parts?: readonly WorkshopRow[]
  /** Shown beside the list, so there is nothing to go back to: closing is a plain cross. */
  beside?: boolean
}

export function PartDetail({
  partId,
  query,
  selection,
  onClose,
  onChange,
  maintenance: listed,
  equipmentNames,
  positionLabel,
  onCare,
  parts = [],
  beside = false,
}: PartDetailProps) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const partQuery: WorkshopQuery = {
    ...query,
    ...selection.range,
    view: 'part',
    part: partId,
    mount: 'period',
    search: undefined,
    status: undefined,
    interval: undefined,
    section: 'items',
    limit: 1,
  }
  const detail = useWorkshop(partQuery, selection.rangeValid && selection.asOfValid)
  const row: WorkshopRow | undefined = detail.data?.part
  // A part that left the list it was opened from, e.g. a tyre stored by a swap, keeps its own reminders.
  const care = useCareSummary(detail.data?.zone)
  const maintenance = listed ?? (row && care.parts([row], []).get(row.target.id))
  // What holds this part: the assembly, with its template, or else the equipment, with its layout.
  const location = selection.historical ? row?.at : row?.today
  const parentId = location?.parentId
  const holderGearId = parentId ? undefined : location?.gearId
  const holderDetail = useWorkshop(
    parentId
      ? { view: 'part', part: parentId, section: 'items', limit: 1 }
      : { view: 'equipment', gear: holderGearId, section: 'items', limit: 1 },
    !!(parentId || holderGearId) && selection.rangeValid && selection.asOfValid,
  )
  const parent: WorkshopRow | undefined = parentId ? holderDetail.data?.part : undefined
  const holderGear = holderGearId ? holderDetail.data?.gear : undefined
  const zone = detail.data?.zone ?? 'UTC'
  if (!row || !location) {
    return (
      <div className="space-y-3">
        {onClose && (
          <button type="button" className={secondaryClass} onClick={onClose}>
            <ChevronLeft className="size-4" aria-hidden="true" />
            {t('workshop.parts.back')}
          </button>
        )}
        <ReadState rows={4} pending failed={detail.isError} onRetry={detail.refetch} />
      </div>
    )
  }
  const namedGearId = location.gearId ?? location.presumedGearId
  const gearName = namedGearId && equipmentNames?.get(namedGearId)
  // A part in an assembly is named with the assembly and its position there, e.g. a tyre on its wheel.
  const parentName = location.parentId && (parts.find(item => item.target.id === location.parentId) ?? parent)?.name
  const holderTemplate = parent ? assemblyTemplate(schema, parent) : holderGear && layoutOf(schema, holderGear)
  // On equipment the page names its positions; in an assembly the assembly's layout does.
  const position =
    location.slot &&
    ((!location.parentId && positionLabel?.(location.slot)) ||
      partPositionLabel(location.slot, holderTemplate, language, schema))
  // A proposal takes no changes before it is confirmed.
  const actions = !!onChange && !selection.historical && confirmed(row)
  const typeLabel = partTypeLabel(schema, row, language)
  const types = componentTypeMap(schema)
  // A retired or consumed part has left service: it takes no work.
  const ended = location.state === 'retired' || location.state === 'consumed'
  const age = row.age && formatPartAge(row.age, zone, t)
  const { record, edit } = careActions(row, onChange, onCare)

  return (
    <article className="min-w-0 space-y-3">
      {onClose && !beside && (
        <button type="button" className={secondaryClass} onClick={onClose}>
          <ChevronLeft className="size-4" aria-hidden="true" />
          {t('workshop.parts.back')}
        </button>
      )}
      <div className="flex items-center gap-3">
        <PartIcon
          typeKey={row.typeKey}
          types={types}
          icon={row.definition?.defaults?.icon}
          size={44}
          illustrated
          className="shrink-0"
        />
        <div className="min-w-0">
          <h2 className="wrap-anywhere text-lg font-semibold">
            {row.name}
            <PartNumber of={row} />
          </h2>
          <p className="text-sm text-neutral-600 dark:text-neutral-400">
            {[typeLabel, brandModelName(row, row.name)].filter(Boolean).join(' · ')}
          </p>
        </div>
        {onClose && beside && (
          <button
            type="button"
            className="ms-auto shrink-0 cursor-pointer self-start rounded-lg p-1.5 text-neutral-500 hover:bg-neutral-100 hover:text-neutral-900 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT dark:text-neutral-400 dark:hover:bg-neutral-800 dark:hover:text-neutral-100"
            aria-label={t('common.close')}
            onClick={onClose}
          >
            <X className="size-4" aria-hidden="true" />
          </button>
        )}
      </div>
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
        <span className="rounded-full bg-neutral-100 px-2 py-0.5 font-medium text-neutral-800 dark:bg-neutral-800 dark:text-neutral-200">
          {[t(partStateLabel(location)), location.parentId ? parentName : gearName, position]
            .filter(Boolean)
            .join(' · ')}
        </span>
        {location.since && (
          <span className="text-neutral-600 dark:text-neutral-400">
            {t('workshop.parts.since', { date: partDate(location.since, zone, i18n.language) })}
          </span>
        )}
        {age && row.age && (
          <span className="text-neutral-600 dark:text-neutral-400">
            {[t('workshop.parts.age.label', { age }), partAgeBasis(row.age, i18n.language, t)]
              .filter(Boolean)
              .join(' · ')}
          </span>
        )}
      </div>
      <div className="space-y-3 pt-1">
        <PartMaintenance
          heading
          value={maintenance ?? { tasks: [] }}
          onCreate={actions && !ended ? () => onChange?.('interval', row) : undefined}
          onRecord={actions ? record : undefined}
          onEdit={actions && onCare ? edit : undefined}
        />
        <p className="text-xs text-neutral-600 dark:text-neutral-400">{t('workshop.parts.todayState')}</p>
      </div>
    </article>
  )
}
