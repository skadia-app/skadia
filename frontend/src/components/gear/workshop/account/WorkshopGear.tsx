import { useEffect } from 'react'
import { ChevronDown, FolderCog, PackagePlus, Plus, Shapes } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { WorkshopView } from '@/api/workshop'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { CatalogManager } from '../catalog/CatalogManager'
import { startCapture } from '../catalog/drafts'
import { useCareSummary } from '../careSummary'
import { HistoryPanel } from '../history/HistoryPanel'
import { primaryClass, secondaryClass, partSegment, partSegmentItem } from '../controls'
import { partPlace } from '../partPlace'
import { useWorkshopSelection } from '../selection'
import { gearNames } from '../rows'
import { useWorkshopEditors } from '../WorkshopEditors'
import { useWorkshopLinks } from '../workshopLinks'
import { workshopImage } from '../WorkshopThumbnail'
import { ScrollFade } from '../ScrollFade'
import { ReferenceDate, showsReferenceDate, UsagePeriod } from '../WorkshopRange'
import { AccountAnalysis } from './AccountAnalysis'
import { AccountMaintenance } from './AccountMaintenance'
import { AccountStock } from './AccountStock'
import { readEquipmentFilters } from './equipment'
import { WorkshopHome } from './WorkshopHome'

/** The areas of the equipment page. Comparisons are a view of the history. */
const accountTabs = ['home', 'inventory', 'maintenance', 'history'] as const
/** Pages below the areas, each with its own address. */
const accountPages = ['analysis', 'templates'] as const
type AccountTab = (typeof accountTabs)[number] | (typeof accountPages)[number]
const addresses: readonly AccountTab[] = [...accountTabs, ...accountPages]

// Links built for an equipment page (parts, care, costs) land on the matching account page; the
// account keeps the purchases without equipment with its parts.
const aliases: Record<string, AccountTab> = { components: 'inventory', wear: 'maintenance', costs: 'inventory' }

export interface WorkshopGearProps {
  /** The live inventory head of the account; its revision starts every confirmation. */
  view: WorkshopView
}

/** The equipment page of an account whose history is kept in the workshop. */
export function WorkshopGear({ view }: WorkshopGearProps) {
  const { t } = useTranslation()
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
    inventoryNeeded: tab !== 'home',
  })
  const rows = editors.inventory
  const equipmentNames = gearNames(rows)
  const maintenance = care.parts(rows, view.rotations ?? [], notice => links.openNotice(notice))
  // Phones wrap the tabs into rows of full-height targets instead of a strip that scrolls out of sight.
  const trigger = 'shrink-0 data-[state=active]:text-accent-DEFAULT max-sm:min-h-10 max-sm:flex-auto'
  // An account without equipment, parts or entries gets a welcome instead of tools for empty lists.
  const empty = view.counts.items === 0 && !view.counts.events && !view.counts.proposals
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
          selection={selection}
          selectedPartId={links.partId}
          onSelect={id => links.edit({ component: id })}
          place={partPlace(links.search.get('place'))}
          onPlaceChange={place => links.edit({ place: place === 'all' ? null : place }, true)}
          onChange={editors.open}
          maintenance={maintenance}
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
      {editors.element}
    </Tabs>
  )
}
