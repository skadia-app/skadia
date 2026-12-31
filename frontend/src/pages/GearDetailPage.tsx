import { useEffect, useState } from 'react'
import { useParams, Link, Navigate, useSearchParams } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { invalidateAfterGearChange } from '@/lib/gearInvalidation'
import { getActiveSchema } from '@/lib/gearSchema'
import { gearTypeScope } from '@/lib/gearSchemaHelpers'
import { fetchActivity } from '@/api/activities'
import { ApiError } from '@/api/client'
import { fetchGear, fetchGearDetail, updateGear, updateGearStatus, getGearCosts } from '@/api/gear'
import type { Gear, GearStatus } from '@/api/types'
import { useWorkshop, type WorkshopView } from '@/api/workshop'
import GearForm, { type GearFormDraft } from '@/components/GearForm'
import GearDetailHeader from '@/components/gear/detail/GearDetailHeader'
import GearDetailTabs from '@/components/gear/detail/GearDetailTabs'
import BikeSetupsSection from '@/components/gear/detail/BikeSetupsSection'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { EquipmentTypeCheck } from '@/components/gear/workshop/account/equipment'
import { EquipmentCare } from '@/components/gear/workshop/detail/EquipmentCare'
import { EquipmentComponents } from '@/components/gear/workshop/detail/EquipmentComponents'
import { EquipmentCosts } from '@/components/gear/workshop/detail/EquipmentCosts'
import { EquipmentOverview } from '@/components/gear/workshop/detail/EquipmentOverview'
import { HistoryPanel } from '@/components/gear/workshop/history/HistoryPanel'
import { PageSkeleton } from '@/components/gear/workshop/PageSkeleton'
import { useHeldDraft } from '@/components/gear/workshop/HeldDraft'
import { useWorkshopSelection } from '@/components/gear/workshop/selection'
import { useRecords } from '@/components/gear/workshop/useRecords'
import { useWorkshopNotice } from '@/components/gear/workshop/useWorkshopNotice'
import { useWorkshopEditors } from '@/components/gear/workshop/WorkshopEditors'
import { ScrollFade } from '@/components/gear/workshop/ScrollFade'
import { WorkshopHeader } from '@/components/gear/workshop/WorkshopHeader'
import { normalizeDetailSearch, useWorkshopLinks } from '@/components/gear/workshop/workshopLinks'
import { useWorkshopRequired, WorkshopAccountNotice } from '@/components/gear/workshop/WorkshopRequired'
import { useCurrentUserId } from '@/providers/UserProvider'

const workshopTabs = ['components', 'wear', 'history', 'costs', 'setups', 'data'] as const

/**
 * Whether the account keeps its equipment history in the workshop. Until it
 * does, or when the workshop cannot be read, the page keeps its original tabs.
 * Equipment the workshop does not know, e.g. one still awaiting review, stays
 * on the original page; any other failure is reported as `unavailable`.
 */
function useWorkshopMode(gearId?: string) {
  const user = useCurrentUserId()
  const base = useWorkshop({ view: 'equipment', gear: gearId, limit: 1 }, !!gearId)
  const enabled = !!gearId && user !== 'anon'
  const view = base.data?.activated ? base.data : undefined
  const mode = view ? 'workshop' : base.data || base.isError || !enabled ? 'legacy' : 'pending'
  const unavailable = base.isError && !(base.error instanceof ApiError && base.error.status === 404)
  return { mode, view, takeover: base.data?.takeover, unavailable, retry: () => void base.refetch() } as const
}

/**
 * Where an address of merged or converted equipment now leads: merged
 * equipment continues as the kept record, equipment converted into a part
 * opens that part. Undefined when the address is current.
 */
function redirectLocation(view: WorkshopView | undefined, gearId: string | undefined, search: URLSearchParams) {
  if (!view?.redirectedFrom) return undefined
  if (view.view === 'part' && view.part) {
    const next = new URLSearchParams()
    for (const key of ['period', 'from', 'through', 'asOf']) {
      const value = search.get(key)
      if (value) next.set(key, value)
    }
    next.set('tab', 'components')
    next.set('component', view.part.target.id)
    return `/gear?${next}`
  }
  const target = view.gear?.target.id
  if (!target || target === gearId) return undefined
  const params = search.toString()
  return `/gear/${encodeURIComponent(target)}${params ? `?${params}` : ''}`
}

export default function GearDetailPage() {
  const { id } = useParams<{ id: string }>()
  const user = useCurrentUserId()
  return <GearDetail key={`${user}/${id}`} id={id} />
}

function GearDetail({ id }: { id?: string }) {
  const queryClient = useQueryClient()
  const { t } = useTranslation()
  const [editing, setEditing] = useState(false)
  const [search, setSearch] = useSearchParams()
  const workshop = useWorkshopMode(id)
  // Original editors can meet an account that was taken over meanwhile, e.g. in another tab.
  const held = useHeldDraft(workshop.mode === 'workshop')
  const required = useWorkshopRequired(workshop.mode === 'legacy' || held.held)

  const { data: gear, isLoading } = useQuery({
    queryKey: ['gear-detail', id],
    queryFn: () => fetchGearDetail(id!),
    enabled: !!id,
  })

  const costs = useQuery({
    queryKey: ['gear-costs', id],
    queryFn: () => getGearCosts(id!),
    // The workshop has its own cost page; only the original page shows this total.
    enabled: !!id && workshop.mode !== 'pending' && (!workshop.view || held.held),
  })

  // A total that could not be refreshed may be wrong by now.
  const costSummary = costs.isError ? undefined : costs.data

  // Older links keep opening their target; the address is rewritten without a new history entry.
  const redirect = redirectLocation(workshop.view, id, search)
  // A workshop that failed to load must not strip its deep links, e.g. a history or costs tab.
  useEffect(() => {
    if (workshop.mode === 'pending' || redirect || workshop.unavailable || held.held) return
    const next = normalizeDetailSearch(search, workshop.mode === 'workshop')
    if (next) setSearch(next, { replace: true, preventScrollReset: true })
  }, [search, setSearch, workshop.mode, redirect, workshop.unavailable, held.held])

  function cacheGear(updated: Gear) {
    queryClient.setQueryData(['gear-detail', id], updated)
    queryClient.invalidateQueries({ queryKey: ['gear'] })
  }

  const updateMutation = useMutation({
    mutationFn: (data: Partial<Gear>) => updateGear(id!, data),
    onSuccess: updated => {
      cacheGear(updated)
      void invalidateAfterGearChange(queryClient)
      setEditing(false)
    },
  })

  const statusMutation = useMutation({
    mutationFn: (status: GearStatus) => updateGearStatus(id!, status),
    onSuccess: cacheGear,
  })

  if (redirect) return <Navigate to={redirect} replace />

  // The legacy record of merged or converted equipment is gone; wait for the workshop to name its successor.
  if (isLoading || workshop.mode === 'pending') {
    return <PageSkeleton />
  }

  if (!gear) {
    return (
      <div className="flex flex-col items-center justify-center h-64 gap-4">
        <span className="text-neutral-400">{t('gearPages.detail.notFound')}</span>
        <Link to="/gear" className="text-sm text-accent-DEFAULT hover:text-accent-600">
          {t('gearPages.common.backToOverview')}
        </Link>
      </div>
    )
  }

  if (workshop.view && !held.held) {
    return <WorkshopDetail key={gear.id} gear={gear} base={workshop.view} draft={held.carried} />
  }

  return (
    <div className="space-y-6" {...held.watch}>
      <Link
        to="/gear"
        className="inline-flex items-center gap-1 text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-200 transition-colors"
      >
        <span>&#8592;</span> {t('gearPages.detail.allGear')}
      </Link>

      <WorkshopAccountNotice
        required={required}
        held={held}
        onRetry={workshop.unavailable ? workshop.retry : undefined}
        takeover={workshop.takeover}
      />

      {editing ? (
        <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100 mb-4">
            {t('gearPages.actions.edit')}
          </h2>
          <GearForm
            gear={gear}
            categoryScope={gearTypeScope(getActiveSchema(), gear.type, gear.scope)}
            onSave={data => updateMutation.mutate(data)}
            onCancel={() => setEditing(false)}
            isSaving={updateMutation.isPending}
            draftRef={held.draft}
          />
        </div>
      ) : (
        <>
          <GearDetailHeader
            gear={gear}
            onEdit={() => setEditing(true)}
            onStatusChange={statusMutation.mutate}
            statusPending={statusMutation.isPending}
          />
          <GearDetailTabs
            gear={gear}
            costSummary={costSummary ?? null}
            onSportsSave={predicates => updateMutation.mutate({ applicable_sport_predicates: predicates })}
          />
        </>
      )}
    </div>
  )
}

function WorkshopDetail({
  gear,
  base,
  draft,
}: {
  gear: Gear
  base: WorkshopView
  /** Entries of the original form made before the account moved here. */
  draft?: GearFormDraft
}) {
  const { t } = useTranslation()
  const selection = useWorkshopSelection(base.zone)
  const links = useWorkshopLinks(gear.id)
  const valid = selection.rangeValid && selection.asOfValid
  const head = useWorkshop({ view: 'equipment', gear: gear.id, ...selection.range, limit: 1 }, valid)
  // An invalid or pending range keeps the last complete view of the equipment on screen.
  const view = head.data ?? base
  const parts = useRecords({ view: 'equipment', gear: gear.id, ...selection.range }, valid, true)
  const rows = parts.view?.items ?? []
  const categoryScope = gearTypeScope(getActiveSchema(), gear.type, gear.scope)
  const isBike = categoryScope === 'bike'
  const requested = workshopTabs.find(tab => tab === links.tab) ?? 'components'
  const tab = requested === 'setups' && !isBike ? 'components' : requested
  const { data: equipment } = useQuery({ queryKey: ['gear'], queryFn: () => fetchGear(undefined) })
  const equipmentNames = new Map(equipment?.map(item => [item.id, item.name]))
  if (view.gear) equipmentNames.set(gear.id, view.gear.name)
  const editors = useWorkshopEditors({
    view,
    gear,
    gearRow: view.gear,
    rows,
    links,
    categoryScope,
    draft,
    asOf: selection.historical ? view.asOf : undefined,
    inventoryNeeded: tab === 'wear' && links.search.get('care') === 'rotation',
  })
  const notice = useWorkshopNotice(view.gear, links)
  // The first notice is that part's own work, so the header need not repeat it.
  const [partBeside, setPartBeside] = useState(false)
  // Equipment opened from an activity names that activity instead of a generic "activity start".
  const activity = useQuery({
    queryKey: ['activity', selection.selection.activity],
    queryFn: () => fetchActivity(selection.selection.activity as string),
    enabled: !!selection.selection.activity,
  })
  const activityTitle = activity.data ? activity.data.display_title || activity.data.title || undefined : undefined
  const detail = { gear, head: view, rows, selection, links, editors }
  const due = view.gear?.notices?.counts.due ?? 0
  // Phones wrap the tabs into rows of full-height targets instead of a strip that scrolls out of sight.
  const trigger =
    'shrink-0 max-sm:min-h-10 max-sm:flex-auto max-sm:px-2 rounded-none border-b-2 border-transparent px-3 py-2 hover:text-neutral-900 dark:hover:text-neutral-100 data-[state=active]:border-accent-DEFAULT data-[state=active]:bg-transparent data-[state=active]:text-accent-DEFAULT data-[state=active]:shadow-none dark:data-[state=active]:bg-transparent dark:data-[state=active]:text-accent-DEFAULT'

  return (
    <Tabs value={tab} onValueChange={links.switchTab} className="space-y-3 sm:space-y-4">
      <WorkshopHeader
        gear={gear}
        equipment={equipment}
        row={view.gear}
        typeCheck={view.gear && !selection.historical && <EquipmentTypeCheck row={view.gear} links={links} />}
        totals={view.gear?.totals}
        selection={selection}
        zone={view.zone}
        snapshotAt={selection.historical ? view.asOf : undefined}
        activityTitle={activityTitle}
        photoDocumentId={view.gear?.photoDocumentId}
        inventoryHref={links.url()}
        scopeHref={links.url(undefined, { type: categoryScope })}
        onEquipmentChange={next => links.navigate(links.url(next, { tab: tab === 'components' ? null : tab }))}
        onAddEquipment={() => editors.openEquipment('create')}
        onEdit={() => editors.openEquipment('edit')}
        onStatusChange={status => editors.openEquipment('status', status)}
        notice={notice && { ...notice, brief: partBeside }}
        suspension={rows.some(row => row.typeKey === 'bike.shock' && row.today.gearId === gear.id)}
      >
        {/* The header scrolls away and the tab bar stays pinned below the app bar. */}
        <div
          data-sticky-bar
          className="sticky top-14 z-20 -mx-1 mt-1 border-b border-neutral-200 bg-white px-1 dark:border-neutral-800 dark:bg-neutral-950 [@media(max-height:32rem)]:static"
        >
          <ScrollFade>
            <TabsList
              aria-label={t('workshop.detail.tabs.label')}
              className="h-auto w-full flex-wrap justify-start gap-x-1 rounded-none bg-transparent p-0 sm:w-max sm:flex-nowrap dark:bg-transparent"
            >
              <TabsTrigger value="components" className={trigger}>
                {t('gearPages.components.title')}
              </TabsTrigger>
              <TabsTrigger
                value="wear"
                className={trigger}
                aria-label={
                  due > 0
                    ? `${t('workshop.detail.tabs.wear')}, ${t('workshop.care.counts.due', { count: due })}`
                    : undefined
                }
              >
                {t('workshop.detail.tabs.wear')}
                {due > 0 && <span aria-hidden="true" className="ms-1.5 size-2 rounded-full bg-red-600" />}
              </TabsTrigger>
              <TabsTrigger value="history" className={trigger}>
                {t('workshop.history.title')}
              </TabsTrigger>
              <TabsTrigger value="costs" className={trigger}>
                {t('workshop.costs.title')}
              </TabsTrigger>
              {isBike && (
                <TabsTrigger value="setups" className={trigger}>
                  {t('gearPages.setups.title')}
                </TabsTrigger>
              )}
              <TabsTrigger value="data" className={trigger}>
                {t('workshop.detail.tabs.data')}
              </TabsTrigger>
            </TabsList>
          </ScrollFade>
        </div>
      </WorkshopHeader>
      <TabsContent value="components">
        <EquipmentComponents
          {...detail}
          partsPending={parts.pending}
          retryParts={parts.failed ? parts.retry : undefined}
          equipmentNames={equipmentNames}
          onBesideChange={setPartBeside}
        />
      </TabsContent>
      <TabsContent value="wear">
        <EquipmentCare {...detail} />
      </TabsContent>
      <TabsContent value="history">
        <HistoryPanel
          gearId={gear.id}
          rows={view.gear ? [view.gear, ...rows, ...editors.inventory] : rows}
          selection={selection}
          links={links}
          zone={view.zone}
          start={editors.start}
          onRetroactive={editors.onRetroactive}
        />
      </TabsContent>
      <TabsContent value="costs">
        <EquipmentCosts {...detail} />
      </TabsContent>
      {isBike && (
        <TabsContent value="setups">
          <BikeSetupsSection gearId={gear.id} />
        </TabsContent>
      )}
      <TabsContent value="data">
        <EquipmentOverview gear={gear} row={view.gear} zone={view.zone} links={links} editors={editors} />
      </TabsContent>
      {editors.element}
    </Tabs>
  )
}
