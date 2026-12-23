import { ChevronDown, ChevronRight } from 'lucide-react'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopMetric, WorkshopMount, WorkshopRow } from '@/api/workshop'
import type { SupportedLanguage } from '@/i18n/languages'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import type { ComponentType, WorkshopTemplate } from '@/lib/generatedGearSchema'
import { type EffectiveGearSchema, useGearSchema } from '@/lib/gearSchema'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { PartFacts } from './PartFacts'
import { PartIcon, resolvePartIcon } from './PartIcon'
import { partPositionLabel, partStateLabel, partTypeLabel } from './partPresentation'
import { usageText } from './activityLabel'
import { inlineLinkClass } from './controls'
import { partDate } from './dates'
import { usageMetricLabels } from '@/lib/gearUsageMetrics'
import { partGroup, partGroupNamer } from './partGroups'
import { groupPartRows, partTreeNodes, type PartTreeNode } from './partTree'
import { brandModelName } from './identityCodes'
import { PartNumber } from './PartNumber'

interface RowProps {
  rows: WorkshopRow[]
  selectedPartId?: string | null
  onSelect: (id: string) => void
  metrics: readonly WorkshopMetric[]
  equipmentNames?: ReadonlyMap<string, string>
  types: ReadonlyMap<string, ComponentType>
  gearId?: string
  renderImage?: (part: WorkshopRow) => ReactNode
  zone: string
  template: WorkshopTemplate | undefined
  mount: WorkshopMount
}

/** What the rows ask about the whole list, answered without searching it again for each of them. */
function listNames({ rows, template }: RowProps, schema: EffectiveGearSchema, language: SupportedLanguage) {
  const parts = new Map(rows.map(row => [row.target.id, row.name]))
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
  const groups = groupPartRows(props.rows, props.types, props.template, props.mount)
  const nameGroup = partGroupNamer(groups, { t, language, fallback: t('workshop.parts.otherGroup') })
  return (
    <div className="overflow-hidden rounded-xl border border-neutral-200 dark:border-neutral-800">
      {groups.map(group => {
        const key = `group:${group.key}`
        const nodes = partTreeNodes(group.nodes)
        const open =
          !isCollapsed(key) || expandResults || nodes.some(node => node.row.target.id === props.selectedPartId)
        const groupName = nameGroup(group)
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
  return (
    <div>
      {/* The part name stretches over the whole row, so a click anywhere selects it;
          other controls stay on top. */}
      <div
        className={`relative flex min-w-0 items-center gap-2 border-t border-neutral-200 px-3 py-2.5 sm:px-4 dark:border-neutral-800 ${selected ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15' : 'hover:bg-neutral-50 dark:hover:bg-neutral-900/40'}`}
      >
        <div className="flex min-w-0 grow items-center gap-1" style={{ paddingInlineStart: Math.min(depth, 3) * 28 }}>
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
            <PartName row={row} props={props} nested={depth > 0}>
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
        <ChevronRight className="size-4 shrink-0 text-neutral-400 rtl:rotate-180" aria-hidden="true" />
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
  nested,
  children,
}: {
  row: WorkshopRow
  props: ListProps
  /** Shown below its assembly, which then need not be named again. */
  nested?: boolean
  /** Further lines below the name. */
  children?: ReactNode
}) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const location = props.mount === 'asOf' ? row.at : row.today
  const position = props.names.position(row.group?.position ?? location.position)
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
  const assemblyName = !nested && props.names.part(location.parentId)
  const place =
    position || mountedWithout
      ? [gearName, !position && assemblyName, typeLabel, position]
      : [typeLabel, t(partStateLabel(location)), gearName, assemblyName]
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
          className={`wrap-anywhere text-start text-sm font-semibold ${row.target.id === props.selectedPartId ? inlineLinkClass : 'cursor-pointer rounded hover:underline focus-visible:outline-2 focus-visible:outline-accent-DEFAULT'} after:absolute after:inset-0 after:content-['']`}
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
