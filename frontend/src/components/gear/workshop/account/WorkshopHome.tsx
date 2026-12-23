import { useDeferredValue, type ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { ArrowRight, ChevronRight, LayoutGrid, List, PackagePlus, Plus, Radio, Search, Smartphone } from 'lucide-react'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { fetchDevices } from '@/api/hardware'
import { useWorkshop, type WorkshopRow } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { gearTypeScope, componentTypeMap } from '@/lib/gearSchemaHelpers'
import { GEAR_CATEGORY_SCOPES, gearCategoryLabel } from '@/lib/gearSchemaTypes'
import { useCareSummary } from '../careSummary'
import { linkClass, mutedClass, primaryClass, secondaryClass, partSegment, partSegmentItem } from '../controls'
import { careTone } from '../maintenance/careTone'
import { type Attention, attention, reminder } from '../maintenance/noticeState'
import { PartIcon } from '../PartIcon'
import { statusLabel } from '../partPresentation'
import type { useWorkshopSelection } from '../selection'
import { UsagePeriod } from '../WorkshopRange'
import { useRecords } from '../useRecords'
import type { useWorkshopLinks } from '../workshopLinks'
import { EquipmentCards } from './EquipmentCards'
import { EquipmentList } from './EquipmentList'
import { useGearNameDetails } from '../equipmentNames'
import {
  byAttention,
  equipmentQuery,
  equipmentStatuses,
  readEquipmentFilters,
  scopeIcons,
  type EquipmentViewProps,
} from './equipment'
import { RecentWork } from './RecentWork'
import { useAddressText } from './useAddressText'
import { brandModelName } from '../identityCodes'
import { PartNumber } from '../PartNumber'
import { LoadFailed, Loading } from '../readState'

export interface WorkshopHomeProps {
  links: ReturnType<typeof useWorkshopLinks>
  selection: ReturnType<typeof useWorkshopSelection>
  zone: string
  renderImage?: EquipmentViewProps['renderImage']
  renderPartImage?: (row: WorkshopRow) => ReactNode
  /** The account has neither equipment nor parts yet: one welcome block replaces the lists. */
  empty?: boolean
  onAddGear?: () => void
  onAddPart?: () => void
}

const panel =
  'min-w-0 overflow-hidden rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950'
const panelHeader =
  'flex min-h-11 flex-wrap items-center justify-between gap-2 border-b border-neutral-200 px-4 py-2 dark:border-neutral-800'
const select = `${secondaryClass} max-w-full bg-white dark:bg-neutral-950`
const rowButton =
  'flex w-full min-w-0 cursor-pointer items-center gap-3 px-4 py-2.5 text-start hover:bg-neutral-50 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT dark:hover:bg-neutral-900'
const dot: Record<Attention, string> = {
  due: 'bg-rose-500',
  soon: 'bg-amber-500',
  clarify: 'bg-neutral-400',
  none: 'bg-emerald-500',
}

/**
 * The account's workshop home: equipment first, open maintenance and free stock beside it,
 * recent entries below, and categories without equipment as a quiet second group.
 */
export function WorkshopHome(props: WorkshopHomeProps) {
  if (props.empty) return <WorkshopWelcome onAddGear={props.onAddGear} onAddPart={props.onAddPart} />
  return <WorkshopOverview {...props} />
}

/** The numbers of recording devices and sensors, once one of them is known. */
function useDeviceCounts() {
  const { data: recorders } = useQuery({ queryKey: ['devices', 'recorder'], queryFn: () => fetchDevices('recorder') })
  const { data: sensors } = useQuery({ queryKey: ['devices', 'sensor'], queryFn: () => fetchDevices('sensor') })
  return recorders || sensors ? { recorders: recorders?.length, sensors: sensors?.length } : undefined
}

/** The first visit of an account without equipment or parts: what to do first, nothing else. */
function WorkshopWelcome({ onAddGear, onAddPart }: Pick<WorkshopHomeProps, 'onAddGear' | 'onAddPart'>) {
  const { t } = useTranslation()
  const devices = useDeviceCounts()
  return (
    <div className="space-y-8">
      <section
        className="space-y-3 rounded-xl border border-neutral-200 px-4 py-6 sm:px-6 dark:border-neutral-800"
        aria-labelledby="home-welcome"
      >
        <h2 id="home-welcome" className="text-lg font-semibold">
          {t('workshop.home.welcome.title')}
        </h2>
        <div className="flex flex-wrap gap-2">
          {onAddGear && (
            <button type="button" className={primaryClass} onClick={onAddGear}>
              <Plus className="size-4" aria-hidden="true" />
              {t('workshop.home.welcome.addGear')}
            </button>
          )}
          {onAddPart && (
            <button type="button" className={secondaryClass} onClick={onAddPart}>
              <PackagePlus className="size-4" aria-hidden="true" />
              {t('workshop.home.addPart')}
            </button>
          )}
        </div>
      </section>
      {devices && (
        <section className="space-y-3" aria-labelledby="home-devices">
          <h2 id="home-devices" className="text-sm font-medium text-neutral-600 dark:text-neutral-400">
            {t('workshop.home.devices')}
          </h2>
          <ul className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <DeviceTiles {...devices} />
          </ul>
        </section>
      )}
    </div>
  )
}

function DeviceTiles({ recorders, sensors }: { recorders?: number; sensors?: number }) {
  const { t } = useTranslation()
  return (
    <>
      <QuietTile
        to="/hardware/recorder"
        icon={<Smartphone className="size-4" aria-hidden="true" />}
        title={t('gearPages.gearPage.recorders')}
        description={t('gearPages.gearPage.categories.recorders')}
        count={recorders}
      />
      <QuietTile
        to="/hardware/sensor"
        icon={<Radio className="size-4" aria-hidden="true" />}
        title={t('gearPages.gearPage.sensors')}
        description={t('gearPages.gearPage.categories.sensors')}
        count={sensors}
      />
    </>
  )
}

function WorkshopOverview({ links, selection, zone, renderImage, renderPartImage }: WorkshopHomeProps) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const schema = useGearSchema()
  const care = useCareSummary(zone)
  const filters = readEquipmentFilters(links.search)
  const [search, setSearch] = useAddressText(filters.search, text => setFilter({ search: text || null }))
  const deferredSearch = useDeferredValue(filters.search)
  const valid = selection.rangeValid && selection.asOfValid
  const equipment = useRecords(
    { ...equipmentQuery({ ...filters, search: deferredSearch }), ...selection.range },
    valid,
    true,
  )
  const allEquipment = useRecords({ view: 'inventory', kind: 'gear', section: 'items' }, true, true)
  const notices = useWorkshop({
    view: 'inventory',
    section: 'notices',
    maintenance: 'open',
    category: filters.category,
    limit: 20,
  })
  // The server lists service entries newest first.
  const recent = useWorkshop({ view: 'inventory', section: 'events', limit: 5 })
  // The same filter the inventory applies: a part inside a stored assembly is in storage, but not free.
  const stock = useWorkshop({
    view: 'inventory',
    kind: 'part',
    section: 'items',
    status: 'available',
    category: filters.category,
    limit: 5,
  })
  const devices = useDeviceCounts()

  // Equipment that needs attention comes first.
  const rows = byAttention(equipment.view?.items ?? [])
  const matches = equipment.view?.counts.items
  const filtered = !!(filters.category || filters.search || filters.status !== 'active')
  const stockRows = stock.data?.items ?? []
  const stockCount = stock.data?.counts.items
  const used = new Set((allEquipment.view?.items ?? []).map(row => gearTypeScope(schema, row.typeKey, row.scope)))
  const emptyScopes = allEquipment.view ? GEAR_CATEGORY_SCOPES.filter(scope => !used.has(scope)) : []
  const page = notices.data?.notices
  const types = componentTypeMap(schema)

  function setFilter(changes: Record<string, string | null>) {
    links.edit(changes, true)
  }
  const openPlan = () => links.edit({ tab: 'maintenance', care: null, focus: null, careFilter: 'open' })
  const nameDetails = useGearNameDetails(allEquipment.view?.items ?? rows)
  const viewProps = { rows, links, renderImage, nameDetails, zone }

  return (
    <div className="space-y-8">
      <div className="grid items-start gap-6 lg:grid-cols-[minmax(0,11fr)_minmax(0,9fr)]">
        <section className="min-w-0 space-y-3 lg:col-start-1 lg:row-start-1" aria-labelledby="home-equipment">
          <div className="flex flex-wrap items-start justify-between gap-x-4 gap-y-2">
            <h2 id="home-equipment" className="text-lg font-semibold">
              {t('gearPages.gearPage.title')}
              {matches !== undefined && (
                <span className="ms-1 text-sm font-normal text-neutral-500 dark:text-neutral-400">· {matches}</span>
              )}
            </h2>
            <UsagePeriod state={selection} zone={zone} scope="list" />
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <label className="relative min-w-0 grow basis-40">
              <Search
                className="pointer-events-none absolute start-2 top-1/2 size-4 -translate-y-1/2 text-neutral-500"
                aria-hidden="true"
              />
              <input
                type="search"
                value={search}
                onChange={event => setSearch(event.target.value)}
                aria-label={t('workshop.home.search')}
                placeholder={t('workshop.home.search')}
                className={`${secondaryClass} w-full min-w-0 cursor-text ps-8`}
              />
            </label>
            <select
              aria-label={t('workshop.home.filterCategory')}
              className={select}
              value={filters.category ?? ''}
              onChange={event => setFilter({ type: event.target.value || null })}
            >
              <option value="">{t('workshop.home.allCategories')}</option>
              {GEAR_CATEGORY_SCOPES.map(scope => (
                <option key={scope} value={scope}>
                  {gearCategoryLabel(scope, language)}
                </option>
              ))}
            </select>
            <select
              aria-label={t('workshop.home.filterStatus')}
              className={select}
              value={filters.status}
              onChange={event => setFilter({ status: event.target.value === 'active' ? null : event.target.value })}
            >
              {equipmentStatuses.map(status => (
                <option key={status} value={status}>
                  {t(`gearPages.status.${status}`)}
                </option>
              ))}
            </select>
            <div className={partSegment} role="group" aria-label={t('workshop.home.layoutTitle')}>
              {(['cards', 'list'] as const).map(layout => {
                const Icon = layout === 'cards' ? LayoutGrid : List
                return (
                  <button
                    key={layout}
                    type="button"
                    className={`${partSegmentItem(filters.layout === layout)} min-h-7`}
                    aria-pressed={filters.layout === layout}
                    aria-label={t(`workshop.home.layout.${layout}`)}
                    onClick={() => setFilter({ layout: layout === 'list' ? 'list' : null })}
                  >
                    <Icon className="size-4" aria-hidden="true" />
                  </button>
                )
              })}
            </div>
          </div>
          {equipment.failed ? (
            <LoadFailed onRetry={equipment.retry} />
          ) : !equipment.view || equipment.pending ? (
            <Loading text={t('gearPages.common.loadingGear')} rows={4} />
          ) : rows.length ? (
            filters.layout === 'list' ? (
              <EquipmentList {...viewProps} />
            ) : (
              <EquipmentCards {...viewProps} />
            )
          ) : (
            <div className={`${panel} space-y-2 px-4 py-4 text-sm`}>
              <p>
                {t(
                  filtered
                    ? filters.category && !filters.search && filters.status === 'active'
                      ? 'gearPages.gearPage.emptyCategory'
                      : 'workshop.home.noMatches'
                    : 'workshop.home.empty',
                )}
              </p>
              {filtered && (
                <button
                  type="button"
                  className={secondaryClass}
                  onClick={() => setFilter({ type: null, status: null, search: null })}
                >
                  {t('workshop.parts.clearFilters')}
                </button>
              )}
            </div>
          )}
        </section>

        {/* Phones show open maintenance first, then the equipment; wide screens keep both lists in a side column. */}
        <div className="contents lg:col-start-2 lg:row-span-2 lg:row-start-1 lg:block lg:min-w-0 lg:space-y-6">
          <section className={`${panel} order-first lg:order-none`} aria-labelledby="home-maintenance">
            <div className={panelHeader}>
              <h2 id="home-maintenance" className="text-sm font-semibold">
                {t('workshop.home.openMaintenance')}
                {page && (
                  <span className="ms-1 font-normal text-neutral-500 dark:text-neutral-400">· {page.matches}</span>
                )}
              </h2>
              <button type="button" className={`${linkClass} inline-flex items-center gap-1`} onClick={openPlan}>
                {t('workshop.home.toPlan')}
                <ArrowRight className="size-4" aria-hidden="true" />
              </button>
            </div>
            {notices.isError ? (
              <LoadFailed onRetry={notices.refetch} className="px-4 py-3" />
            ) : !page ? (
              <Loading text={t('workshop.care.loading.tasks')} rows={2} className="px-4 py-3" />
            ) : page.rows?.length ? (
              <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">
                {page.rows.map(notice => {
                  const item = care.summary(notice)
                  const level = attention(reminder(notice))
                  return (
                    <li key={notice.id}>
                      {/* On narrow screens the state wraps below the title instead of squeezing it. */}
                      <button
                        type="button"
                        className={`${rowButton} flex-wrap gap-y-1`}
                        onClick={() => links.openNotice(notice)}
                      >
                        <span className={`size-2.5 shrink-0 rounded-full ${dot[level]}`} aria-hidden="true" />
                        <span className="min-w-0 flex-1 basis-40">
                          <span className="block text-sm font-medium wrap-break-word">{care.subject(notice)}</span>
                          <span className="block text-xs text-neutral-600 wrap-anywhere dark:text-neutral-400">
                            {notice.gearName ?? t('workshop.home.inStock')}
                          </span>
                          {item.when && (
                            <span className="block text-xs text-neutral-600 wrap-anywhere dark:text-neutral-400">
                              {item.when}
                            </span>
                          )}
                        </span>
                        {item.detail && (
                          <span
                            className={`ms-auto shrink-0 rounded-full px-2 py-0.5 text-xs font-medium ${careTone[level].chip}`}
                          >
                            {item.detail}
                          </span>
                        )}
                      </button>
                    </li>
                  )
                })}
              </ul>
            ) : (
              <p className={`px-4 py-3 ${mutedClass}`}>{t('workshop.header.noNotices')}</p>
            )}
            {!!page && page.matches > (page.rows?.length ?? 0) && (
              <div className="border-t border-neutral-200 px-4 py-2 dark:border-neutral-800">
                <button type="button" className={linkClass} onClick={openPlan}>
                  {t('workshop.detail.overview.allNotices', { count: page.matches })}
                </button>
              </div>
            )}
          </section>

          <section className={panel} aria-labelledby="home-stock">
            <div className={panelHeader}>
              <h2 id="home-stock" className="text-sm font-semibold">
                {t('workshop.home.stock')}
                {stockCount !== undefined && (
                  <span className="ms-1 font-normal text-neutral-500 dark:text-neutral-400">· {stockCount}</span>
                )}
              </h2>
              {/* Leads to the whole stock, whatever category is chosen here. */}
              <button
                type="button"
                className={`${linkClass} inline-flex items-center gap-1`}
                onClick={() => links.edit({ tab: 'inventory', component: null, place: 'available' })}
              >
                {t('workshop.home.toStock')}
                <ArrowRight className="size-4" aria-hidden="true" />
              </button>
            </div>
            {stock.isError ? (
              <LoadFailed className="px-4 py-3" onRetry={() => void stock.refetch()} />
            ) : stockCount === undefined ? (
              <Loading rows={3} className="px-4 py-3" />
            ) : stockRows.length ? (
              <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">
                {stockRows.map(row => (
                  <li key={row.target.id}>
                    <button
                      type="button"
                      className={rowButton}
                      onClick={() => links.edit({ tab: 'inventory', component: row.target.id })}
                    >
                      <PartIcon
                        typeKey={row.typeKey}
                        types={types}
                        icon={row.definition?.defaults?.icon}
                        size={34}
                        illustrated
                        className="shrink-0"
                      />
                      {renderPartImage?.(row)}
                      <span className="min-w-0 flex-1">
                        <span className="block text-sm font-medium wrap-anywhere">
                          {row.name}
                          <PartNumber of={row} />
                        </span>
                        <span className="block text-xs text-neutral-600 wrap-anywhere dark:text-neutral-400">
                          {brandModelName(row, row.name)}
                        </span>
                      </span>
                      <span className="shrink-0 rounded-full bg-neutral-100 px-2 py-0.5 text-xs font-medium text-neutral-700 dark:bg-neutral-800 dark:text-neutral-200">
                        {t(statusLabel(row.today.state))}
                      </span>
                      <ChevronRight className="size-4 shrink-0 text-neutral-400" aria-hidden="true" />
                    </button>
                  </li>
                ))}
              </ul>
            ) : (
              <p className={`px-4 py-3 ${mutedClass}`}>
                {t(filters.category ? 'workshop.home.stockEmptyCategory' : 'workshop.home.stockEmpty')}
              </p>
            )}
          </section>
        </div>

        <section className={`${panel} lg:col-start-1 lg:row-start-2`} aria-labelledby="home-recent">
          <div className={panelHeader}>
            <h2 id="home-recent" className="text-sm font-semibold">
              {t('workshop.home.recent')}
            </h2>
            <button
              type="button"
              className={`${linkClass} inline-flex items-center gap-1`}
              onClick={() =>
                links.edit({ tab: 'maintenance', care: 'log', component: null, focus: null, careFilter: null })
              }
            >
              {t('workshop.home.allWork')}
              <ArrowRight className="size-4" aria-hidden="true" />
            </button>
          </div>
          <RecentWork
            events={recent.data?.events ?? undefined}
            zone={zone}
            pending={recent.isPending}
            failed={recent.isError}
            onRetry={recent.refetch}
            equipment={allEquipment.view?.items ?? []}
            onOpen={event =>
              links.edit({ tab: 'maintenance', care: 'log', component: null, focus: event.id, careFilter: null })
            }
          />
        </section>
      </div>

      {(emptyScopes.length > 0 || devices) && (
        <section className="space-y-3" aria-labelledby="home-more">
          <h2 id="home-more" className="text-sm font-medium text-neutral-600 dark:text-neutral-400">
            {t('workshop.home.moreCategories')}
          </h2>
          <ul className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            {emptyScopes.map(scope => {
              const Icon = scopeIcons[scope]
              return (
                <QuietTile
                  key={scope}
                  to={links.url(undefined, { type: scope })}
                  icon={<Icon className="size-4" aria-hidden="true" />}
                  title={gearCategoryLabel(scope, language)}
                  description={t(`gearPages.gearPage.categories.${scope}`)}
                />
              )
            })}
            <DeviceTiles {...devices} />
          </ul>
        </section>
      )}
    </div>
  )
}

function QuietTile({
  to,
  icon,
  title,
  description,
  count,
}: {
  to: string
  icon: ReactNode
  title: string
  description: string
  count?: number
}) {
  return (
    <li>
      <Link
        to={to}
        className="flex h-full min-w-0 gap-3 rounded-xl border border-dashed border-neutral-200 p-3 text-neutral-600 hover:border-accent-400 hover:text-neutral-900 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT dark:border-neutral-800 dark:text-neutral-400 dark:hover:text-neutral-100"
      >
        <span className="mt-0.5 shrink-0">{icon}</span>
        <span className="min-w-0 flex-1">
          <span className="flex items-center justify-between gap-2 text-sm font-medium">
            {title}
            {!!count && <span className="tabular-nums">{count}</span>}
          </span>
          <span className="block text-xs">{description}</span>
        </span>
      </Link>
    </li>
  )
}
