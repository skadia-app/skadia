import { ArrowDown, ArrowLeftRight, ArrowUp, ArrowUpDown, ChevronDown, ChevronRight } from 'lucide-react'
import type { TFunction } from 'i18next'
import type { CSSProperties, ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopMetric, WorkshopMount, WorkshopRow } from '@/api/workshop'
import type { SupportedLanguage } from '@/i18n/languages'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import type { ComponentType, WorkshopTemplate } from '@/lib/generatedGearSchema'
import { type EffectiveGearSchema, useGearSchema } from '@/lib/gearSchema'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatWorkshopTotal } from './format'
import { PartFacts } from './PartFacts'
import { countTexts } from './maintenance/noticeState'
import { PartIcon, resolvePartIcon } from './PartIcon'
import { offersSwap } from './editor/plan'
import { bikeFamilyOf, displayMount, layoutOf } from './editor/catalog'
import { PartMaintenance } from './PartMaintenance'
import {
  bikeMountPositionLabel,
  partPositionLabel,
  partStateLabel,
  partTypeLabel,
  type WorkshopPartChange,
  type WorkshopPartMaintenance,
  type WorkshopPartTaskState,
} from './partPresentation'
import { usageText } from './activityLabel'
import { inlineLinkClass } from './controls'
import { partDate } from './dates'
import { usageMetricLabels } from '@/lib/gearUsageMetrics'
import { partGroup, partGroupNamer } from './partGroups'
import { groupPartRows, partTreeNodes, urgentFirst, type PartTreeNode } from './partTree'
import { brandModelName } from './identityCodes'
import { usePartActionLabel } from './usePartActionLabel'
import { confirmed } from './rows'
import { PartNumber } from './PartNumber'

interface RowProps {
  rows: WorkshopRow[]
  selectedPartId?: string | null
  onSelect: (id: string) => void
  metrics: readonly WorkshopMetric[]
  maintenance?: ReadonlyMap<string, WorkshopPartMaintenance>
  equipmentNames?: ReadonlyMap<string, string>
  types: ReadonlyMap<string, ComponentType>
  gearId?: string
  renderImage?: (part: WorkshopRow) => ReactNode
  zone: string
  template: WorkshopTemplate | undefined
  mount: WorkshopMount
  onChange?: WorkshopPartChange
  /** Phones: parts that need attention come first. */
  compact?: boolean
}

/** What the rows ask about the whole list, answered without searching it again for each of them. */
function listNames({ rows, template }: RowProps, schema: EffectiveGearSchema, language: SupportedLanguage) {
  const parts = new Map(rows.map(row => [row.target.id, row]))
  const positions = new Map<string, string>()
  return {
    part: (id: string | undefined) => (id ? parts.get(id) : undefined),
    position(key = '') {
      let name = positions.get(key)
      if (name === undefined) {
        // Lists across equipment have no single template: name the position from the template that has it.
        const layout =
          template ?? schema.templates?.find(item => item.gearType && item.slots.some(slot => slot.key === key))
        name = partPositionLabel(key, layout, language, schema)
        positions.set(key, name)
      }
      return name
    },
  }
}

type ListProps = RowProps & { names: ReturnType<typeof listNames> }

export type PartSort = { by: 'name' | WorkshopMetric; direction: 'ascending' | 'descending' }

export function PartGroups({
  isCollapsed,
  onToggle,
  expandResults,
  ...props
}: RowProps & {
  isCollapsed: (key: string) => boolean
  onToggle: (key: string) => void
  expandResults: boolean
}) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const list = { ...props, names: listNames(props, schema, language) }
  const ordered = groupPartRows(props.rows, props.types, props.template, props.mount)
  const nameGroup = partGroupNamer(ordered, { t, language, fallback: t('workshop.parts.otherGroup') })
  const groups = props.compact ? urgentFirst(ordered, props.maintenance) : ordered
  return (
    <div className="overflow-hidden rounded-xl border border-neutral-200 dark:border-neutral-800">
      {groups.map(group => {
        const key = `group:${group.key}`
        const nodes = partTreeNodes(group.nodes)
        const open =
          !isCollapsed(key) || expandResults || nodes.some(node => node.row.target.id === props.selectedPartId)
        const groupName = nameGroup(group)
        const notices = new Map(
          nodes.flatMap(({ row }) => {
            if (props.gearId && row.today.gearId !== props.gearId) return []
            return (
              props.maintenance
                ?.get(row.target.id)
                ?.tasks.filter(task => task.state !== 'upcoming')
                .map(task => [task.id, task] as const) ?? []
            )
          }),
        )
        const statuses = [...notices.values()]
        const inState = (...states: WorkshopPartTaskState[]) =>
          statuses.filter(task => states.includes(task.state)).length
        const counts = {
          due: inState('overdue', 'due', 'measurement'),
          dueSoon: inState('warning'),
          unclear: inState('unknown'),
        }
        const noticeLabels = [
          [
            'maintenanceCount',
            statuses.filter(
              task =>
                task.state !== 'unknown' && task.state !== 'measurement' && (!task.kind || task.kind === 'maintenance'),
            ).length,
          ],
          [
            'measurementCount',
            statuses.filter(
              task => task.state === 'measurement' || (task.kind === 'measurement' && task.state !== 'unknown'),
            ).length,
          ],
          ['rotationCount', statuses.filter(task => task.kind === 'rotation' && task.state !== 'unknown').length],
          ['unknownCount', statuses.filter(task => task.state === 'unknown').length],
        ] as const
        const noticeDescription = noticeLabels
          .filter(([, count]) => count > 0)
          .map(([label, count]) => t(`workshop.parts.${label}`, { count }))
          .join(' · ')
        return (
          <section key={group.key} className="border-b border-neutral-200 last:border-b-0 dark:border-neutral-800">
            <h3 className="bg-neutral-50 dark:bg-neutral-900/60">
              <button
                type="button"
                className="flex w-full cursor-pointer items-center gap-2 px-3 py-2.5 text-start text-sm font-semibold focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent-DEFAULT"
                aria-expanded={open}
                onClick={() => onToggle(key)}
              >
                {open ? (
                  <ChevronDown className="size-4 shrink-0" aria-hidden="true" />
                ) : (
                  <ChevronRight className="size-4 shrink-0" aria-hidden="true" />
                )}
                <span>{groupName}</span>
                <span className="text-xs font-normal text-neutral-500 tabular-nums dark:text-neutral-400">
                  ({nodes.length})
                </span>
                {/* An open group shows the parts themselves, each with its own state. */}
                {!open && notices.size > 0 && (
                  <span
                    title={noticeDescription}
                    aria-label={noticeDescription}
                    className={`ms-auto rounded-md px-1.5 py-0.5 text-xs ${counts.due ? 'bg-rose-50 text-rose-800 dark:bg-rose-950/50 dark:text-rose-300' : 'bg-neutral-100 text-neutral-700 dark:bg-neutral-800 dark:text-neutral-300'}`}
                  >
                    {countTexts(counts, t)[0]}
                  </span>
                )}
              </button>
            </h3>
            {open &&
              group.nodes.map(node => (
                <PartTreeRow
                  key={node.row.target.id}
                  node={node}
                  depth={0}
                  parents={[]}
                  props={list}
                  isCollapsed={isCollapsed}
                  onToggle={onToggle}
                  expandResults={expandResults}
                />
              ))}
          </section>
        )
      })}
    </div>
  )
}

function PartTreeRow({
  node,
  depth,
  last,
  parents,
  props,
  isCollapsed,
  onToggle,
  expandResults,
}: {
  node: PartTreeNode
  depth: number
  /** The last part of its assembly. */
  last?: boolean
  parents: readonly string[]
  props: ListProps
  isCollapsed: (key: string) => boolean
  onToggle: (key: string) => void
  expandResults: boolean
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const { row } = node
  const key = `part:${row.target.id}`
  const open =
    !isCollapsed(key) ||
    expandResults ||
    partTreeNodes(node.children).some(child => child.row.target.id === props.selectedPartId)
  const selected = row.target.id === props.selectedPartId
  const former = !!(props.gearId && row.today.gearId !== props.gearId)
  // Only a part with something to say about today takes the second column.
  const showsToday = former || !!props.maintenance?.get(row.target.id)?.tasks.length
  return (
    <div>
      {/* Four columns: part, intervals, swap, chevron. The part name stretches over the
          whole row, so a click anywhere selects it; other controls stay on top. */}
      <div
        className={`relative grid min-w-0 grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-x-2 gap-y-1.5 border-t border-neutral-200 px-3 py-2.5 sm:px-4 md:gap-x-3 ${props.gearId ? 'md:grid-cols-[minmax(0,1.05fr)_minmax(0,1fr)_6.5rem_auto]' : 'md:grid-cols-[minmax(0,1.05fr)_minmax(0,1fr)_auto_auto]'} dark:border-neutral-800 ${selected ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15' : 'hover:bg-neutral-50 dark:hover:bg-neutral-900/40'}`}
      >
        <div
          className="col-start-1 row-start-1 flex min-w-0 items-center gap-1"
          style={{ paddingInlineStart: Math.min(depth, 3) * 28 }}
        >
          {node.children.length > 0 && (
            <button
              type="button"
              className="relative z-10 -ms-1.5 cursor-pointer rounded p-1 text-neutral-500 hover:text-neutral-900 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT dark:text-neutral-400 dark:hover:text-neutral-100"
              aria-label={t('workshop.parts.toggleChildren', { name: row.name })}
              aria-expanded={open}
              onClick={() => onToggle(key)}
            >
              {open ? (
                <ChevronDown className="size-3.5" aria-hidden="true" />
              ) : (
                <ChevronRight className="size-3.5" aria-hidden="true" />
              )}
            </button>
          )}
          {depth > 0 && (
            // Joins the part to its assembly above; the last part ends the line.
            <span
              className="pointer-events-none absolute inset-y-0 w-4"
              style={{ insetInlineStart: Math.min(depth, 3) * 28 }}
              aria-hidden="true"
            >
              <span className="absolute start-0 top-0 h-11 w-3 md:h-1/2 rounded-es-md border-b border-s border-neutral-300 dark:border-neutral-700" />
              {!last && (
                <span className="absolute inset-y-0 start-0 border-s border-neutral-300 dark:border-neutral-700" />
              )}
            </span>
          )}
          <div className="min-w-0 grow">
            <PartName row={row} props={props} stretched nested={depth > 0}>
              {parents.length > 0 && (
                // The tree lines show the assembly; screen readers get it by name.
                <p className="sr-only">{parents.join(' › ')}</p>
              )}
              <div className="mt-0.5 flex flex-wrap gap-x-3 gap-y-0.5 text-xs font-medium tabular-nums">
                {props.metrics.map(metric => (
                  <span key={metric} title={t(usageMetricLabels[metric])}>
                    {usageText(t, metric, row.totals, units, partGroup(props.types, row.typeKey)?.sport)}
                  </span>
                ))}
                <PartFacts row={row} zone={props.zone} />
              </div>
            </PartName>
          </div>
        </div>
        {showsToday && (
          <div
            className="col-span-3 col-start-1 min-w-0 ps-(--indent) md:col-span-1 md:col-start-2 md:row-start-1 md:ps-0 [&_button]:relative [&_button]:z-10"
            style={{ '--indent': `${Math.min(depth, 3) * 28}px` } as CSSProperties}
          >
            <PartToday row={row} props={props} />
          </div>
        )}
        <div className="relative z-10 col-start-2 row-start-1 md:col-start-3 md:justify-self-end">
          <SwapAction row={row} props={props} />
        </div>
        <ChevronRight
          className="col-start-3 row-start-1 size-4 shrink-0 text-neutral-400 md:col-start-4 rtl:rotate-180"
          aria-hidden="true"
        />
      </div>
      {open &&
        node.children.map((child, index) => (
          <PartTreeRow
            key={child.row.target.id}
            node={child}
            depth={depth + 1}
            last={index === node.children.length - 1}
            parents={[...parents, row.name]}
            props={props}
            isCollapsed={isCollapsed}
            onToggle={onToggle}
            expandResults={expandResults}
          />
        ))}
    </div>
  )
}

function PartName({
  row,
  props,
  stretched,
  nested,
  children,
}: {
  row: WorkshopRow
  props: ListProps
  stretched?: boolean
  /** Shown below its assembly, which then need not be named again. */
  nested?: boolean
  /** Further lines below the name. */
  children?: ReactNode
}) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const place = rowPlace(row, props, { schema, language, nested, t })
  const historicalLocation = row.group && props.gearId && row.today.gearId !== props.gearId
  const oldDates =
    historicalLocation &&
    row.group?.end &&
    t('workshop.parts.timeline.span', {
      from: partDate(row.group.start, props.zone, units.options.locale),
      through: partDate(row.group.end, props.zone, units.options.locale),
    })
  return (
    <div className="flex min-w-0 items-center gap-3">
      <PartIcon
        typeKey={row.typeKey}
        types={props.types}
        icon={row.definition?.defaults?.icon}
        size={34}
        illustrated
        className="shrink-0"
      />
      {props.renderImage?.(row)}
      <div className="min-w-0">
        <button
          type="button"
          className={`wrap-anywhere text-start text-sm font-semibold ${row.target.id === props.selectedPartId ? inlineLinkClass : 'cursor-pointer rounded hover:underline focus-visible:outline-2 focus-visible:outline-accent-DEFAULT'} ${stretched ? "after:absolute after:inset-0 after:content-['']" : ''}`}
          aria-current={row.target.id === props.selectedPartId ? 'true' : undefined}
          onClick={() => props.onSelect(row.target.id)}
        >
          {row.name}
          <PartNumber of={row} />
        </button>
        <p className="wrap-anywhere text-xs text-neutral-600 dark:text-neutral-400">
          {[...new Set([brandModelName(row, row.name), ...place, oldDates].filter(Boolean))].join(' · ')}
        </p>
        {children}
      </div>
    </div>
  )
}

/** The bike place belongs to the shown mounting, including when its immediate carrier is stored. */
function rowBikePlace(
  row: WorkshopRow,
  props: ListProps,
  location: WorkshopRow['at'],
  parent: WorkshopRow | undefined,
  schema: EffectiveGearSchema,
  language: SupportedLanguage,
) {
  const group = row.group
  const period = props.mount === 'period' || props.mount === 'former'
  if (period && group && (group.gearId !== location.gearId || group.position !== location.position)) return
  const attached = !!(location.gearId || location.parentId)
  const unknownSide = attached && bikeFamilyOf(schema, row) === 'shift_lever'
  const { meter, mount } = displayMount(schema, row, location, parent, props.mount === 'asOf')
  if (!mount.bikePosition && !unknownSide && !(meter && parent)) return
  const template = parent ? layoutOf(schema, parent) : location.parentId ? undefined : props.template
  return bikeMountPositionLabel(mount, template, language, schema, unknownSide)
}

function rowPlace(
  row: WorkshopRow,
  props: ListProps,
  {
    schema,
    language,
    nested,
    t,
  }: {
    schema: EffectiveGearSchema
    language: SupportedLanguage
    nested?: boolean
    t: TFunction
  },
) {
  const location = props.mount === 'asOf' ? row.at : row.today
  const parent = props.names.part(location.parentId)
  const bikePlace = rowBikePlace(row, props, location, parent, schema, language)
  const position = bikePlace || props.names.position(row.group?.position ?? location.position)
  // The type is named when no icon shows it, and in place of a position a mounted part does not have yet.
  const mountedWithout = !position && location.state === 'mounted'
  const typeLabel =
    mountedWithout || (!row.definition?.defaults?.icon && !resolvePartIcon(row.typeKey, props.types))
      ? partTypeLabel(schema, row, language)
      : undefined
  // Where a mounted part is: its equipment on the account's lists (an equipment page names
  // another equipment of a former part on its own), and its assembly.
  const holderId = location.gearId ?? location.presumedGearId
  const gearName = !props.gearId && holderId && props.equipmentNames?.get(holderId)
  const assemblyName = !nested && parent?.name
  if (bikePlace) {
    const stored = !location.gearId && location.parentId && t(partStateLabel(location))
    return [stored, gearName, assemblyName, typeLabel, position]
  }
  if (position || mountedWithout) return [gearName, !position && assemblyName, typeLabel, position]
  return [typeLabel, t(partStateLabel(location)), gearName, assemblyName]
}

/** Replaces a part mounted on this equipment, straight from its row. */
function SwapAction({ row, props }: { row: WorkshopRow; props: RowProps }) {
  const schema = useGearSchema()
  const actionLabel = usePartActionLabel()
  const mountedHere = !!props.gearId && row.today.gearId === props.gearId
  if (!props.onChange || !mountedHere || !confirmed(row) || !offersSwap(schema, row, row.today)) return null
  const label = actionLabel('swap', row)
  return (
    <button
      type="button"
      className="inline-flex cursor-pointer items-center gap-1.5 whitespace-nowrap rounded-md px-1.5 py-1 text-xs text-neutral-600 hover:bg-neutral-200 hover:text-neutral-900 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT max-md:min-h-9 max-md:min-w-9 max-md:justify-center dark:text-neutral-300 dark:hover:bg-neutral-700 dark:hover:text-white"
      aria-label={`${label}: ${row.name}`}
      onClick={() => props.onChange?.('swap', row)}
    >
      <ArrowLeftRight className="size-3.5" aria-hidden="true" />
      <span className="max-md:sr-only">{label}</span>
    </button>
  )
}

function PartToday({ row, props }: { row: WorkshopRow; props: RowProps }) {
  const { t } = useTranslation()
  const former = !!(props.gearId && row.today.gearId !== props.gearId)
  const currentGear = row.today.gearId && props.equipmentNames?.get(row.today.gearId)
  const maintenance = props.maintenance?.get(row.target.id)
  return (
    <div className="space-y-1">
      {former && (
        <p className="text-xs text-neutral-600 dark:text-neutral-400">
          {currentGear ? t('workshop.parts.todayAt', { name: currentGear }) : t(partStateLabel(row.today))}
        </p>
      )}
      <PartMaintenance value={maintenance} />
    </div>
  )
}

export function PartTable({
  sort,
  onSort,
  ...props
}: RowProps & { sort?: PartSort; onSort: (sort: PartSort) => void }) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const list = { ...props, names: listNames(props, schema, supportedLanguageFrom(i18n.language)) }
  const collator = new Intl.Collator(i18n.language, { numeric: true })
  const units = useUnitFormatters()
  const rows = [...props.rows].sort((a, b) => {
    if (!sort) return 0
    const byName = collator.compare(a.name, b.name)
    if (sort.by === 'name') return sort.direction === 'ascending' ? byName : -byName
    const valueA = a.totals[sort.by]?.value
    const valueB = b.totals[sort.by]?.value
    if (valueA === undefined || valueB === undefined) return valueA === valueB ? byName : valueA === undefined ? 1 : -1
    return (sort.direction === 'ascending' ? valueA - valueB : valueB - valueA) || byName
  })
  function sortHeading(by: PartSort['by'], label: string) {
    const active = sort?.by === by
    const direction = active ? sort.direction : undefined
    const Icon = !direction ? ArrowUpDown : direction === 'ascending' ? ArrowUp : ArrowDown
    return (
      <th
        className={`px-3 py-2 font-semibold ${by === 'name' ? 'sticky start-0 z-10 bg-neutral-50 text-start dark:bg-neutral-900' : 'text-end'}`}
        aria-sort={direction}
        key={by}
      >
        <button
          type="button"
          className={`inline-flex cursor-pointer items-center gap-1 rounded text-sm focus-visible:outline-2 focus-visible:outline-accent-DEFAULT ${active ? 'text-accent-DEFAULT' : ''}`}
          onClick={() => onSort({ by, direction: active && direction === 'ascending' ? 'descending' : 'ascending' })}
        >
          {label}
          <Icon className="size-3 shrink-0" aria-hidden="true" />
        </button>
      </th>
    )
  }
  return (
    <div className="overflow-x-auto rounded-lg border border-neutral-200 dark:border-neutral-800">
      <table className="w-full text-sm">
        <thead className="bg-neutral-50 dark:bg-neutral-900">
          <tr>
            {sortHeading('name', t('workshop.parts.title'))}
            {props.metrics.map(metric => sortHeading(metric, t(usageMetricLabels[metric])))}
            {props.maintenance && (
              <th className="px-3 py-2 text-start font-semibold">{t('workshop.parts.todayState')}</th>
            )}
            {props.gearId && props.onChange && (
              <th className="px-3 py-2">
                <span className="sr-only">{t('workshop.parts.actions.swap')}</span>
              </th>
            )}
          </tr>
        </thead>
        <tbody className="divide-y divide-neutral-200 dark:divide-neutral-800">
          {rows.map(row => (
            <tr
              key={row.target.id}
              className={row.target.id === props.selectedPartId ? 'bg-accent-DEFAULT/10' : undefined}
            >
              <th
                scope="row"
                className="sticky start-0 z-10 min-w-32 max-w-52 bg-white px-3 py-2 text-start font-normal dark:bg-neutral-950"
              >
                <PartName row={row} props={list} />
                <p className="flex flex-wrap gap-x-2 text-xs font-medium tabular-nums">
                  <PartFacts row={row} zone={props.zone} />
                </p>
              </th>
              {props.metrics.map(metric => (
                <td key={metric} className="whitespace-nowrap px-3 py-2 text-end tabular-nums">
                  {formatWorkshopTotal(metric, row.totals, units)}
                </td>
              ))}
              {props.maintenance && (
                <td className="min-w-44 px-3 py-2">
                  <PartToday row={row} props={props} />
                </td>
              )}
              {props.gearId && props.onChange && (
                <td className="px-3 py-2 text-end">
                  <SwapAction row={row} props={props} />
                </td>
              )}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
