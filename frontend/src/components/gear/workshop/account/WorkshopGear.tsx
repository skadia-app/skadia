import { useEffect } from 'react'
import { ChevronDown, FolderCog, ListChecks, PackagePlus, Plus, Shapes } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { WorkshopChange, WorkshopTarget, WorkshopView } from '@/api/workshop'
import type { GearFormDraft } from '@/components/GearForm'
import GearMergePanel from '@/components/GearMergePanel'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { CatalogManager } from '../catalog/CatalogManager'
import { startCapture } from '../catalog/drafts'
import { useCareSummary } from '../careSummary'
import { HistoryPanel } from '../history/HistoryPanel'
import { primaryClass, secondaryClass, partSegment, partSegmentItem } from '../controls'
import { ReviewCenter } from '../review/ReviewCenter'
import { partPlace } from '../partPlace'
import { partStateLabel } from '../partPresentation'
import { useWorkshopSelection } from '../selection'
import { confirmed, nameOf, gearNames } from '../rows'
import { useWorkshopEditors } from '../WorkshopEditors'
import { useWorkshopLinks } from '../workshopLinks'
import { workshopImage } from '../WorkshopThumbnail'
import { ScrollFade } from '../ScrollFade'
import { ReferenceDate, showsReferenceDate, UsagePeriod } from '../WorkshopRange'
import { AccountAnalysis } from './AccountAnalysis'
import { AccountMaintenance } from './AccountMaintenance'
import { AccountStock } from './AccountStock'
import { readEquipmentFilters } from './equipment'
import { useOpenReviews } from './openReviews'
import { WorkshopHome } from './WorkshopHome'
import { fmtNumber } from '@/lib/format'

/** The areas of the equipment page. Comparisons are a view of the history. */
const accountTabs = ['home', 'inventory', 'maintenance', 'history'] as const
/** Pages below the areas, each with its own address. */
const accountPages = ['analysis', 'templates', 'review'] as const
type AccountTab = (typeof accountTabs)[number] | (typeof accountPages)[number]
const addresses: readonly AccountTab[] = [...accountTabs, ...accountPages]

// Links built for an equipment page (parts, care, costs) land on the matching account page; the
// account keeps the purchases without equipment with its parts.
const aliases: Record<string, AccountTab> = { components: 'inventory', wear: 'maintenance', costs: 'inventory' }

/** Confirms that two records are one item; the history of the source moves to the primary. */
function mergeChange(source: WorkshopTarget, primary: WorkshopTarget): WorkshopChange<object> {
  return {
    kind: 'merge',
    at: new Date().toISOString(),
    target: source,
    data: { primaryId: primary.id },
  }
}

export interface WorkshopGearProps {
  /** The live inventory head of the account; its revision starts every confirmation. */
  view: WorkshopView
  /** New equipment entered in the original form before the account moved here. */
  draft?: GearFormDraft
}

/** The equipment page of an account whose history is kept in the workshop. */
export function WorkshopGear({ view, draft }: WorkshopGearProps) {
  const { t, i18n } = useTranslation()
  const care = useCareSummary(view.zone)
  const selection = useWorkshopSelection(view.zone)
  const links = useWorkshopLinks()
  const filters = readEquipmentFilters(links.search)
  const alias = aliases[links.tab]
  const tab = alias ?? addresses.find(name => name === links.tab) ?? 'home'
  const editors = useWorkshopEditors({
    view,
    rows: [],
    links,
    categoryScope: filters.category,
    draft,
    inventoryNeeded: tab !== 'home',
  })
  const rows = editors.inventory
  const equipmentNames = gearNames(rows)
  // Phones wrap the tabs into rows of full-height targets instead of a strip that scrolls out of sight.
  const trigger = 'shrink-0 data-[state=active]:text-accent-DEFAULT max-sm:min-h-10 max-sm:flex-auto'
  // An account without equipment, parts or entries gets a welcome instead of tools for empty lists.
  const empty = view.counts.items === 0 && !view.counts.events && !view.counts.proposals
  const openReviews = useOpenReviews(view)
  // On the parts page adding a part is the main action.
  const createClass = tab === 'inventory' ? secondaryClass : primaryClass

  useEffect(() => {
    if (alias) links.edit({ tab: alias }, true)
  }, [alias, links])

  function open(next: string) {
    links.edit({
      tab: next === 'home' ? null : next,
      component: null,
      care: null,
      focus: null,
      careFilter: null,
      history: null,
      editor: null,
      position: null,
      equipment: null,
      place: null,
      secondFrom: null,
      secondThrough: null,
    })
  }

  return (
    <Tabs value={tab === 'analysis' ? 'history' : tab} onValueChange={open} className="space-y-6">
      <div className="space-y-2">
        <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
          <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">
            {t('gearPages.gearPage.title')}
          </h1>
          <div className="flex flex-wrap items-center gap-2">
            {/* The parts page offers the same action with its list. */}
            {!empty && tab !== 'inventory' && (
              <button
                type="button"
                className={`${secondaryClass} max-md:hidden`}
                onClick={() => editors.open('create')}
              >
                <PackagePlus className="size-4" aria-hidden="true" />
                {t('workshop.home.addPart')}
              </button>
            )}
            {/* Templates and the catalog serve creating equipment, so they open from its button. */}
            <div className="flex">
              {!empty && (
                <button
                  type="button"
                  className={`${createClass} inline-flex items-center gap-1.5 rounded-e-none`}
                  onClick={() => editors.openEquipment('create')}
                >
                  <Plus className="size-4" aria-hidden="true" />
                  {t('gearPages.actions.addGear')}
                </button>
              )}
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <button
                    type="button"
                    className={
                      empty
                        ? `${secondaryClass}`
                        : `${createClass} inline-flex items-center rounded-s-none px-2 ${tab === 'inventory' ? 'border-s-0' : 'border-s border-white/40'}`
                    }
                    aria-label={empty ? undefined : t('workshop.home.createMenu')}
                  >
                    {empty && t('workshop.home.createMenu')}
                    <ChevronDown className="size-4" aria-hidden="true" />
                  </button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  {!empty && (
                    <DropdownMenuItem className="md:hidden" onSelect={() => editors.open('create')}>
                      <PackagePlus className="size-4" aria-hidden="true" />
                      {t('workshop.home.addPart')}
                    </DropdownMenuItem>
                  )}
                  {!empty && (
                    <DropdownMenuItem
                      onSelect={() => {
                        startCapture()
                        open('templates')
                      }}
                    >
                      <Shapes className="size-4" aria-hidden="true" />
                      {t('workshop.catalog.fromInventory')}
                    </DropdownMenuItem>
                  )}
                  <DropdownMenuItem onSelect={() => open('templates')}>
                    <FolderCog className="size-4" aria-hidden="true" />
                    {t('workshop.catalog.title')}
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            </div>
          </div>
        </div>
        {showsReferenceDate(selection) && <ReferenceDate state={selection} zone={view.zone} />}
      </div>
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <ScrollFade className="-mx-1 min-w-0 px-1 max-sm:w-full">
          <TabsList
            aria-label={t('workshop.home.tabs.label')}
            className="h-auto w-full flex-wrap justify-start sm:w-max sm:flex-nowrap"
          >
            {accountTabs.map(name => (
              <TabsTrigger key={name} value={name} className={trigger}>
                {t(`workshop.home.tabs.${name}`)}
              </TabsTrigger>
            ))}
          </TabsList>
        </ScrollFade>
        {(!empty || openReviews > 0) && (
          <button
            type="button"
            aria-current={tab === 'review' ? 'page' : undefined}
            className={`inline-flex min-h-8 cursor-pointer items-center gap-1.5 rounded-lg px-2 py-1 text-sm hover:bg-neutral-100 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT max-sm:min-h-10 dark:hover:bg-neutral-800 ${
              tab === 'review' ? 'font-medium text-accent-DEFAULT' : 'text-neutral-700 dark:text-neutral-300'
            }`}
            onClick={() => open('review')}
          >
            <ListChecks className="size-4" aria-hidden="true" />
            {t('workshop.review.title')}{' '}
            {openReviews > 0 && (
              <>
                <span
                  aria-hidden="true"
                  className="rounded-full bg-amber-100 px-1.5 text-xs font-medium text-amber-900 tabular-nums dark:bg-amber-900/50 dark:text-amber-100"
                >
                  {fmtNumber(openReviews, {}, i18n.language)}
                </span>
                <span className="sr-only">{t('workshop.review.openCount', { count: openReviews })}</span>
              </>
            )}
          </button>
        )}
      </div>
      <TabsContent value="home">
        <WorkshopHome
          links={links}
          selection={selection}
          zone={view.zone}
          renderImage={workshopImage}
          renderPartImage={row => workshopImage(row)}
          empty={empty}
          onAddGear={() => editors.openEquipment('create')}
          onAddPart={() => editors.open('create')}
        />
      </TabsContent>
      <TabsContent value="inventory" className="space-y-4">
        {!empty && <UsagePeriod state={selection} zone={view.zone} scope="parts" />}
        <AccountStock
          zone={view.zone}
          rows={rows}
          inventoryPending={editors.inventoryPending}
          retryParts={editors.retryInventory}
          selection={selection}
          selectedPartId={links.partId}
          onSelect={id => links.edit({ component: id })}
          place={partPlace(links.search.get('place'))}
          onPlaceChange={place => links.edit({ place: place === 'all' ? null : place }, true)}
          onChange={editors.open}
          onCare={editors.openCare}
          maintenanceFor={care.forList(rows, view.rotations ?? [], notice => links.openNotice(notice))}
          equipmentNames={equipmentNames}
          renderImage={row => workshopImage(row)}
        />
      </TabsContent>
      <TabsContent value="maintenance" className="space-y-4">
        {!empty && <UsagePeriod state={selection} zone={view.zone} scope="care" />}
        <AccountMaintenance head={view} rows={rows} selection={selection} links={links} editors={editors} />
      </TabsContent>
      <TabsContent value="history" className="space-y-4">
        {!empty && (
          <div className={partSegment} role="group" aria-label={t('workshop.home.historyViews.label')}>
            {(['history', 'analysis'] as const).map(name => (
              <button
                key={name}
                type="button"
                className={partSegmentItem(tab === name)}
                aria-pressed={tab === name}
                onClick={() => tab !== name && open(name)}
              >
                {t(`workshop.home.historyViews.${name}`)}
              </button>
            ))}
          </div>
        )}
        {tab === 'analysis' ? (
          <AccountAnalysis head={view} rows={rows} selection={selection} links={links} empty={empty} />
        ) : (
          <>
            {!empty && <UsagePeriod state={selection} zone={view.zone} scope="history" />}
            <HistoryPanel
              partId={links.partId}
              rows={rows}
              selection={selection}
              links={links}
              zone={view.zone}
              start={editors.start}
              onRetroactive={editors.onRetroactive}
            />
          </>
        )}
      </TabsContent>
      {tab === 'templates' && (
        <CatalogManager
          revision={view.revision}
          onReview={(changes, revision, saved) => editors.start(changes, saved, revision)}
          onApply={editors.openTemplate}
          equipment={rows.filter(row => row.target.kind === 'gear')}
          inventory={rows.filter(row => row.target.kind === 'part')}
        />
      )}
      {tab === 'review' && (
        <div className="space-y-8">
          <ReviewCenter
            view={view}
            inventory={rows}
            onReview={editors.start}
            moreCases={openReviews > 0}
            onChangeZone={() => editors.openEquipment('zone')}
            {...links.reviewLinks}
          />
          <section aria-labelledby="workshop-duplicates" className="space-y-3">
            <h3 id="workshop-duplicates" className="font-semibold">
              {t('workshop.review.duplicates')}
            </h3>
            <GearMergePanel
              workshop={{
                parts: rows
                  .filter(row => row.target.kind === 'part' && confirmed(row))
                  .map(row => ({
                    target: row.target,
                    typeKey: row.typeKey,
                    name: nameOf(row),
                    place: equipmentNames.get(row.today.gearId ?? '') ?? t(partStateLabel(row.today)),
                  })),
                merge: (source, primary, done) => editors.start([mergeChange(source, primary)], done),
              }}
            />
          </section>
        </div>
      )}
      {editors.element}
    </Tabs>
  )
}
