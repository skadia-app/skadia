import { useState, type ReactNode } from 'react'
import { ArrowLeftRight, ChevronLeft, Ellipsis, Link2, Wrench, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import {
  useWorkshop,
  type WorkshopFilters,
  type WorkshopLocation,
  type WorkshopRow,
  type WorkshopView,
} from '@/api/workshop'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { compareChangeInstants } from './changeTimeValue'
import { formatVolume, formatWorkshopTotal } from './format'
import { PartDocuments } from './PartDocuments'
import { PartIcon } from './PartIcon'
import { measurementText, measurementNumber } from './maintenance/conditionText'
import { careActions } from './careActions'
import type { CareEditor } from './maintenance/types'
import { assemblyTemplate, crankCarrier, defaultsFor, displayMount, layoutOf } from './editor/catalog'
import { allowsIntent, offersSwap, type PartEditorIntent } from './editor/plan'
import { PartAssembly } from './PartAssembly'
import { useCareSummary } from './careSummary'
import { PartMaintenance } from './PartMaintenance'
import { PartOperations } from './PartOperations'
import { alternativeTypes, PartWork } from './PartWork'
import { usePartActionLabel } from './usePartActionLabel'
import { PartUsage } from './PartUsage'
import { formatAgeSince, formatPartAge, partAgeBasis } from './partAge'
import { formatChangeInstant, formatLocalDay, partDate, partInstant } from './dates'
import { assemblySetups } from './partFields'
import { Timeline, type TimelineProps } from './Timeline'
import { isShifter, SidePrecision } from './history/SidePrecision'
import {
  partPositionLabel,
  bikeMountPositionLabel,
  partStateLabel,
  preferredPartMetrics,
  partTypeLabel,
  type WorkshopPartChange,
  type WorkshopPartIntent,
  type WorkshopPartMaintenance,
  type WorkshopPartTask,
} from './partPresentation'
import { secondaryClass, inlineLinkClass, primaryClass } from './controls'
import { usageMetricLabels } from '@/lib/gearUsageMetrics'
import { usePartSelection, type WorkshopSelection } from './selection'
import { brandModelName } from './identityCodes'
import { confirmed } from './rows'
import { LinkList } from './IdentityExtras'
import { PartNumber } from './PartNumber'
import { LoadFailed, ReadState } from './readState'
import { type AssemblySource, useAssemblyParts } from './useAssemblyParts'
import { componentTypeMap } from '@/lib/gearSchemaHelpers'
import { useConfirmation } from './WorkshopConfirmation'
import { useWorkshopLinks } from './workshopLinks'

export interface PartDetailProps extends AssemblySource {
  partId: string
  query: WorkshopFilters
  selection: WorkshopSelection
  onClose?: () => void
  onChange?: WorkshopPartChange
  maintenance?: WorkshopPartMaintenance
  equipmentNames?: ReadonlyMap<string, string>
  /** `past` tells that the part is shown at an earlier day, where nothing is changed. */
  renderMeasurements?: (row: WorkshopRow, past: boolean) => ReactNode
  positionLabel?: (position: string) => string
  /** Opens a maintenance or measurement editor for this part. */
  onCare?: (editor: CareEditor) => void
  /** Shows another part, e.g. one of the parts mounted in this assembly. */
  onSelectPart?: (partId: string) => void
  /** Shown beside the list, so there is nothing to go back to: closing is a plain cross. */
  beside?: boolean
}

type DetailTab = 'maintenance' | 'usage' | 'history' | 'measurements' | 'documents'

function useMountHolder(location: WorkshopLocation | undefined, selection: WorkshopSelection, asOf?: string) {
  // What holds this part: the assembly, with its template and settings, or else the equipment, with its layout.
  const parentId = location?.parentId
  const holderGearId = parentId ? undefined : location?.gearId
  const holderDetail = useWorkshop(
    parentId
      ? {
          view: 'part',
          part: parentId,
          section: 'items',
          limit: 1,
          asOf: selection.historical ? (selection.range.asOf ?? asOf) : undefined,
        }
      : { view: 'equipment', gear: holderGearId, section: 'items', limit: 1 },
    !!(parentId || holderGearId) && selection.rangeValid && selection.asOfValid,
  )
  const parent: WorkshopRow | undefined = parentId ? holderDetail.data?.part : undefined
  const holderGear = holderGearId ? holderDetail.data?.gear : undefined
  return { parent, holderGear }
}

const mainAction = 'grow basis-24 whitespace-nowrap'
export function PartDetail({
  partId,
  query,
  selection: page,
  onClose,
  onChange,
  maintenance: listed,
  equipmentNames,
  renderMeasurements,
  positionLabel,
  onCare,
  onSelectPart,
  parts,
  mountedSnapshot,
  retryParts,
  beside = false,
}: PartDetailProps) {
  const { t, i18n } = useTranslation()
  const actionLabel = usePartActionLabel()
  // The tab belongs to the shown part: another part starts on maintenance.
  const [tabState, setTabState] = useState<{ partId: string; tab: DetailTab }>({ partId, tab: 'maintenance' })
  const tab = tabState.partId === partId ? tabState.tab : 'maintenance'
  const selectTab = (next: string) => setTabState({ partId, tab: next as DetailTab })
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const { selection, day } = usePartSelection(page, partId)
  const partFilters: WorkshopFilters = {
    ...query,
    ...selection.range,
    view: 'part',
    part: partId,
    mount: 'period',
    search: undefined,
    status: undefined,
    interval: undefined,
  }
  const detail = useWorkshop(
    { ...partFilters, section: 'items', limit: 1 },
    selection.rangeValid && selection.asOfValid,
  )
  const row: WorkshopRow | undefined = detail.data?.part
  const assembly = useAssemblyParts({
    detail: detail.data,
    gear: query.gear,
    selection,
    day,
    parts,
    retryParts,
    mountedSnapshot,
  })
  const { location, mounted } = assembly
  // A part that left the list it was opened from, e.g. a tyre stored by a swap, keeps its own reminders.
  const care = useCareSummary(detail.data?.zone)
  const maintenance = listed ?? (row && care.parts([row], []).get(row.target.id))
  const { parent, holderGear } = useMountHolder(location, selection, detail.data?.asOf)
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
  const isAssembly = assembly.isAssembly || crankCarrier(schema, row)
  const identity = row.identity
  const namedGearId = location.gearId ?? location.presumedGearId
  const gearName = namedGearId && equipmentNames?.get(namedGearId)
  // A part in an assembly is named with the assembly and its position there, e.g. a tyre on its wheel.
  const parentName = assembly.parentName ?? parent?.name
  const holderTemplate = parent ? assemblyTemplate(schema, parent) : holderGear && layoutOf(schema, holderGear)
  const shifter = isShifter(schema, row)
  const { mount } = displayMount(schema, row, location, parent, selection.historical)
  const position = partDetailPosition(mount, holderTemplate, language, schema, shifter, positionLabel)
  // The history names positions on the equipment, e.g. the rear tyre.
  const timelinePosition = (key: string) =>
    positionLabel?.(key) || partPositionLabel(key, holderGear ? holderTemplate : undefined, language, schema)
  const photoTab = 'documents'
  // A proposal takes no changes before it is confirmed.
  const actions = !!onChange && !selection.historical && confirmed(row)
  const typeLabel = partTypeLabel(schema, row, language)
  const types = componentTypeMap(schema)
  const behavior = defaultsFor(schema, row).behavior
  // A retired or consumed part has left service: it takes no work or changes of place.
  const ended = location.state === 'retired' || location.state === 'consumed'
  const placed = !!(location.gearId || location.parentId)
  const age = row.age && formatPartAge(row.age, zone, t)
  // A part on a stored assembly has no equipment: it can leave the assembly for storage.
  const onStoredAssembly = !!location.parentId && !location.gearId && !ended
  const allows = (intent: PartEditorIntent) => allowsIntent(schema, row, intent, location)
  const menu: WorkshopPartIntent[] = [
    ...(ended ? [] : (['interval'] as const)),
    ...(onStoredAssembly && allows('store') ? (['detach'] as const) : []),
    ...(['transfer', 'store', 'retire', 'reactivate', 'create', 'edit'] as const).filter(
      intent =>
        allows(intent) &&
        // A free part is mounted with the primary action.
        (intent !== 'transfer' || placed) &&
        (intent !== 'create' || isAssembly),
    ),
  ]
  // Work on the assembly the part sits in; for a fill it already names the last refill.
  const showsWork = actions && allows('work')
  // The work card of a fill tops it up or replaces it, so there is no second way to swap it.
  const swaps = offersSwap(schema, row, location)
  const documents = <PartDocuments partId={partId} readOnly={selection.historical} />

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
      {day && (
        <p
          role="status"
          className="flex flex-wrap items-center gap-x-3 gap-y-1 rounded-lg border border-neutral-200 px-3 py-2 text-sm dark:border-neutral-800"
        >
          <span>{t('workshop.range.partOn', { date: partInstant(day, zone, i18n.language) })}</span>
          <button type="button" className={inlineLinkClass} onClick={() => selection.setAsOf()}>
            {t('workshop.range.leavePartDay')}
          </button>
        </p>
      )}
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
        {/* A part the takeover could not place gets its position where it is. */}
        {actions && location.needsPosition && !shifter && (
          <button type="button" className={inlineLinkClass} onClick={() => onChange?.('position', row)}>
            {t('workshop.parts.actions.position')}
          </button>
        )}
      </div>
      {/* Notes and links are master data: they stay in view whichever tab is open. */}
      {identity?.notes && (
        <p className="wrap-anywhere whitespace-pre-wrap text-sm text-neutral-700 dark:text-neutral-300">
          {identity.notes}
        </p>
      )}
      <LinkList links={identity?.links ?? row.links} />
      {!isAssembly && assembly.onRetry && <LoadFailed onRetry={assembly.onRetry} />}
      {isAssembly && (
        <PartAssembly
          template={layoutOf(schema, row)}
          mounted={mounted}
          pending={assembly.pending}
          onRetry={assembly.onRetry}
          setups={assemblySetups(schema, row, mounted, t, language)}
          types={types}
          onSelectPart={onSelectPart}
          onAttach={actions && !ended ? () => onChange?.('attach', row) : undefined}
          onCreate={actions && !ended ? () => onChange?.('create', row) : undefined}
        />
      )}
      {showsWork && (
        <PartWork
          row={row}
          behavior={behavior}
          place={[parent?.name, position].filter(Boolean).join(' · ')}
          summary={
            row.fill?.lastRefill &&
            (row.fill.lastRefill.volumeMl === undefined
              ? t('workshop.parts.work.lastRefill', {
                  date: partDate(row.fill.lastRefill.at, zone, i18n.language),
                })
              : t('workshop.parts.work.lastRefillVolume', {
                  date: partDate(row.fill.lastRefill.at, zone, i18n.language),
                  volume: formatVolume(row.fill.lastRefill.volumeMl, i18n.language),
                }))
          }
          alternatives={alternativeTypes(schema, row, parent, location.slot)}
          onWork={() => onChange?.('work', row)}
          onRenew={showsWork && behavior === 'fill' ? () => onChange?.('swap', row) : undefined}
          onSwitch={typeKey => onChange?.('swap', row, undefined, { typeKey })}
        />
      )}
      {actions && (
        <div className={ended ? 'flex justify-end' : 'flex items-start gap-2'}>
          {/* The main actions keep their labels on one line; a narrow panel stacks them beside the menu. */}
          {!ended && (
            <div className="flex min-w-0 flex-1 flex-wrap gap-2">
              {placed ? (
                swaps && (
                  <button
                    type="button"
                    className={`${secondaryClass} ${mainAction}`}
                    onClick={() => onChange?.('swap', row)}
                  >
                    <ArrowLeftRight className="size-4" aria-hidden="true" />
                    {actionLabel('swap', row)}
                  </button>
                )
              ) : (
                <button
                  type="button"
                  className={`${primaryClass} ${mainAction}`}
                  onClick={() => onChange?.('mount', row)}
                >
                  <Link2 className="size-4" aria-hidden="true" />
                  {t('workshop.parts.actions.mount')}
                </button>
              )}
              <ServiceAction
                className={`${swaps ? primaryClass : secondaryClass} ${mainAction}`}
                tasks={maintenance?.tasks.filter(task => task.kind === 'maintenance') ?? []}
                onService={taskId => onChange?.('service', row, taskId)}
              />
            </div>
          )}
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <button
                type="button"
                className={secondaryClass}
                aria-label={t('workshop.parts.moreActions', { name: row.name })}
              >
                <Ellipsis className="size-4" aria-hidden="true" />
              </button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              {menu.map(action => (
                <DropdownMenuItem key={action} onSelect={() => onChange?.(action, row)}>
                  {t(`workshop.parts.actions.${action === 'create' ? 'createChild' : action}`)}
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      )}
      {selection.historical && onChange && (
        <button
          type="button"
          className={secondaryClass}
          onClick={() => onChange('backdate', row, undefined, { at: day ?? detail.data?.asOf })}
        >
          {t('workshop.parts.actions.backdate')}
        </button>
      )}
      <Tabs value={tab} onValueChange={selectTab}>
        <TabsList
          aria-label={t('workshop.parts.detailTabs')}
          className="h-auto w-full flex-wrap justify-start gap-x-1 rounded-none border-b border-neutral-200 bg-transparent p-0 dark:border-neutral-800 dark:bg-transparent"
        >
          {['maintenance', 'usage', 'history', ...(renderMeasurements ? ['measurements'] : []), photoTab].map(tab => (
            <TabsTrigger
              key={tab}
              value={tab}
              className="-mb-px whitespace-normal rounded-none border-b-2 border-transparent px-2 py-1.5 text-xs data-[state=active]:border-accent-DEFAULT data-[state=active]:bg-transparent data-[state=active]:text-accent-DEFAULT data-[state=active]:shadow-none dark:data-[state=active]:bg-transparent"
            >
              {t(`workshop.parts.tabs.${tab}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="maintenance" className="space-y-3 pt-1">
          <PartMaintenance
            heading
            value={maintenance ?? { tasks: [] }}
            onCreate={actions && !ended ? () => onChange?.('interval', row) : undefined}
            onRecord={actions ? record : undefined}
            onEdit={actions && onCare ? edit : undefined}
          />
          <p className="text-xs text-neutral-600 dark:text-neutral-400">{t('workshop.parts.todayState')}</p>
          {row.fill && <PartFill fill={row.fill} zone={zone} lastRefill={!showsWork} />}
          <LastMeasurement
            row={row}
            zone={zone}
            onShowAll={renderMeasurements ? () => selectTab('measurements') : undefined}
          />
          <PartLifetime row={row} />
        </TabsContent>
        <TabsContent value="usage" className="space-y-3 pt-1">
          <PartUsage
            row={row}
            query={partFilters}
            equipmentNames={equipmentNames}
            zone={zone}
            selection={selection}
            // The running spans are today's, whatever day the page shows.
            place={
              selection.historical ? undefined : { parent: parentName || undefined, position: position || undefined }
            }
            setups={parent ? assemblySetups(schema, parent, assembly.siblings, t, language) : []}
            onSelectPart={onSelectPart}
            onEdit={actions ? () => onChange?.('edit', row) : undefined}
          />
        </TabsContent>
        <TabsContent value="history" className="space-y-4 pt-1">
          <PartTimeline
            key={partId}
            query={partFilters}
            view={detail.data}
            equipmentNames={equipmentNames}
            positionLabel={timelinePosition}
            onSnapshot={selection.setAsOf}
            row={row}
            shifter={shifter}
            canChange={!!onChange}
            stored={onStoredAssembly}
            historical={selection.historical}
            carrier={parent}
            carrierName={parentName}
          />
          <PartOperations query={partFilters} zone={zone} onSnapshot={selection.setAsOf} />
        </TabsContent>
        {renderMeasurements && (
          <TabsContent value="measurements" className="pt-1">
            {renderMeasurements(row, selection.historical)}
          </TabsContent>
        )}
        <TabsContent value={photoTab} className="space-y-3 pt-1">
          {identity?.purchasedAt && (
            <p className="text-sm">
              {t('gearPages.detail.purchased', {
                date: formatLocalDay(identity.purchasedAt, i18n.language) ?? identity.purchasedAt,
              })}
            </p>
          )}
          {documents}
        </TabsContent>
      </Tabs>
    </article>
  )
}

function partDetailPosition(
  location: WorkshopLocation,
  template: Parameters<typeof partPositionLabel>[1],
  language: Parameters<typeof partPositionLabel>[2],
  schema: ReturnType<typeof useGearSchema>,
  shifter: boolean,
  label?: PartDetailProps['positionLabel'],
) {
  if (location.bikePosition || (shifter && (location.gearId || location.parentId)))
    return bikeMountPositionLabel(location, template, language, schema, shifter)
  // On equipment the page names its positions; in an assembly the assembly's layout does.
  return (
    location.slot &&
    ((!location.parentId && label?.(location.slot)) || partPositionLabel(location.slot, template, language, schema))
  )
}

interface PartTimelineProps extends TimelineProps {
  row: WorkshopRow
  carrier?: WorkshopRow
  carrierName?: string
}

function PartTimeline({
  shifter,
  canChange,
  stored,
  historical,
  row,
  carrier,
  carrierName,
  view,
  ...props
}: PartTimelineProps & { shifter: boolean; canChange: boolean; stored: boolean; historical: boolean }) {
  if (!view || !shifter || !canChange || !confirmed(row)) return <Timeline {...props} view={view} />
  return (
    <EditablePartTimeline
      {...props}
      view={view}
      row={row}
      carrier={carrier}
      carrierName={carrierName}
      showStoredAttachment={stored && !historical}
    />
  )
}

function EditablePartTimeline({
  view,
  row,
  carrier,
  carrierName,
  showStoredAttachment,
  ...props
}: PartTimelineProps & { view: WorkshopView; showStoredAttachment: boolean }) {
  const links = useWorkshopLinks()
  const { start, confirmation } = useConfirmation(view, carrier ? [row, carrier] : [row], links.reviewLinks)
  const { today } = row
  const { t, i18n } = useTranslation()
  return (
    <>
      {row.storedAttachments?.map(span => (
        <div key={span.start} className="flex flex-wrap items-center gap-2">
          <span>{span.carrier}</span>
          <span>
            {t('workshop.bike.period', {
              from: formatChangeInstant(span.start, i18n.language, view.zone),
              through: formatChangeInstant(span.end, i18n.language, view.zone),
            })}
          </span>
          <SidePrecision
            part={row}
            span={span}
            holderName={span.carrier}
            zone={view.zone}
            takenOverAt={view.takenOverAt}
            revision={view.revision}
            onReview={start}
          />
        </div>
      ))}
      {showStoredAttachment && today.directSince && (
        <SidePrecision
          part={row}
          span={{ ...today, partId: row.target.id, start: today.directSince }}
          holderName={carrierName}
          zone={view.zone}
          takenOverAt={view.takenOverAt}
          revision={view.revision}
          onReview={start}
        />
      )}
      <Timeline {...props} view={view} onReviewPrecision={start} />
      {confirmation}
    </>
  )
}

/** Records maintenance; with several tasks it asks which one. */
function ServiceAction({
  className,
  tasks,
  onService,
}: {
  className: string
  tasks: readonly WorkshopPartTask[]
  onService: (taskId?: string) => void
}) {
  const { t } = useTranslation()
  const label = (
    <>
      <Wrench className="size-4" aria-hidden="true" />
      {t('workshop.care.actions.addWork')}
    </>
  )
  if (tasks.length <= 1)
    return (
      <button type="button" className={className} onClick={() => onService(tasks[0]?.id)}>
        {label}
      </button>
    )
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button type="button" className={className}>
          {label}
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start">
        {tasks.map(task => (
          <DropdownMenuItem key={task.id} onSelect={() => onService(task.id)}>
            {task.label}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

/** The newest reading of any measurement series of the part. */
function LastMeasurement({ row, zone, onShowAll }: { row: WorkshopRow; zone: string; onShowAll?: () => void }) {
  const { t, i18n } = useTranslation()
  const names = new Map(row.care?.series?.map(series => [series.id, series]))
  const readings = (row.care?.measurements ?? []).flatMap(status =>
    status.latest ? [{ ...status, latest: status.latest }] : [],
  )
  const latest = readings.sort((a, b) => compareChangeInstants(b.latest.at, a.latest.at))[0]
  if (!latest) return null
  const series = names.get(latest.id)
  const number = measurementNumber(i18n.language)
  return (
    <section className="space-y-1 pt-1">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-sm font-semibold">{t('workshop.parts.lastMeasurement')}</h3>
        {onShowAll && (
          <button type="button" className={`text-sm ${inlineLinkClass}`} onClick={onShowAll}>
            {t('workshop.parts.showAllMeasurements')}
          </button>
        )}
      </div>
      <div className="flex flex-wrap items-baseline justify-between gap-2 text-sm">
        <span className="text-neutral-600 dark:text-neutral-400">
          {[series?.name, partDate(latest.latest.at, zone, i18n.language)].filter(Boolean).join(' · ')}
        </span>
        <span className={`font-semibold tabular-nums ${latest.warning ? 'text-rose-700 dark:text-rose-300' : ''}`}>
          {measurementText(latest.latest.value, series?.unit ?? latest.unit, number, t)}
        </span>
      </div>
    </section>
  )
}

/** Lifetime usage of the part in its preferred metrics. */
function PartLifetime({ row }: { row: WorkshopRow }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const metrics = preferredPartMetrics(row.definition?.defaults?.metrics).filter(metric => row.lifetime[metric])
  if (!metrics.length) return null
  return (
    <section className="space-y-1 pt-1">
      <h3 className="text-sm font-semibold">{t('workshop.parts.lifetimeUsage')}</h3>
      <dl className="grid grid-cols-3 gap-3 tabular-nums">
        {metrics.slice(0, 3).map(metric => (
          <div key={metric} className="min-w-0 text-xs">
            <dt className="text-neutral-600 dark:text-neutral-400">{t(usageMetricLabels[metric])}</dt>
            <dd className="text-sm font-semibold">{formatWorkshopTotal(metric, row.lifetime, units)}</dd>
          </div>
        ))}
      </dl>
    </section>
  )
}

function PartFill({
  fill,
  zone,
  lastRefill = true,
}: {
  fill: NonNullable<WorkshopRow['fill']>
  zone: string
  /** False when the work card above already names the last refill. */
  lastRefill?: boolean
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const number = (ml: number) => formatVolume(ml, units.options.locale)
  const date = fill.since && formatLocalDay(fill.since, units.options.locale)
  const ago = fill.since && formatAgeSince(fill.since, zone, t, { ago: true })
  const known = !!(date && ago)
  // Without a known fill date the count stands on its own instead of counting "since" that date.
  const refills =
    fill.refillCount === undefined
      ? undefined
      : fill.refillCount
        ? t(known ? 'workshop.parts.fill.refills' : 'workshop.parts.fill.refillCount', { count: fill.refillCount })
        : t(known ? 'workshop.parts.fill.noRefills' : 'workshop.parts.fill.noRefillCount')
  const summary = known
    ? t('workshop.parts.fill.since', { date, ago })
    : refills && t('workshop.parts.fill.sinceUnknown')
  return (
    <div className="space-y-2">
      {summary && <p className="text-sm">{[summary, refills].filter(Boolean).join(' · ')}</p>}
      <dl className="grid grid-cols-2 gap-3 text-xs tabular-nums">
        <div>
          <dt>{t('workshop.parts.fill.initial')}</dt>
          <dd className="font-semibold">
            {fill.initialMl === undefined ? t('workshop.parts.fill.initialUnknown') : number(fill.initialMl)}
          </dd>
        </div>
        <div>
          <dt>{t('workshop.parts.fill.refilled')}</dt>
          <dd className="font-semibold">{number(fill.refilledMl)}</dd>
        </div>
        {lastRefill && fill.lastRefill && (
          <div className="col-span-2">
            <dt>{t('workshop.parts.fill.lastRefill')}</dt>
            <dd>
              {partDate(fill.lastRefill.at, zone, units.options.locale, true)}
              {fill.lastRefill.volumeMl !== undefined && ` · ${number(fill.lastRefill.volumeMl)}`}
            </dd>
          </div>
        )}
      </dl>
    </div>
  )
}
