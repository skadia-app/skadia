import { useState } from 'react'
import { useParams, Link, useSearchParams } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { CircleHelp } from 'lucide-react'
import { getActiveSchema } from '@/lib/gearSchema'
import { gearTypeAttributes, gearTypeScope } from '@/lib/gearSchemaHelpers'
import {
  fetchGearDetail,
  updateGear,
  updateGearStatus,
  listBikeSetups,
  createBikeSetup,
  updateBikeSetup,
  deleteBikeSetup,
  activateBikeSetup,
  type BikeSetupCreatePayload,
  type BikeSetupUpdatePayload,
  getGearCosts,
} from '@/api/gear'
import type { Gear, GearStatus, BikeSetup, GearCostSummary, GearDefaultSportPredicate } from '@/api/types'
import { formatDuration } from '@/lib/utils'
import GearForm from '@/components/GearForm'
import GearDocumentSection from '@/components/GearDocumentSection'
import { Tabs, TabsList, TabsTrigger, TabsContent } from '@/components/ui/tabs'
import GearGeometryTab from '@/components/gear/GearGeometryTab'
import GearSportsTab from '@/components/gear/GearSportsTab'
import GearComponentsTab from '@/components/gear/GearComponentsTab'
import GearWearTab from '@/components/gear/GearWearTab'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { distanceInputUnit, formatWeight } from '@/lib/units'
import GearDetailHeader from '@/components/gear/detail/GearDetailHeader'
import { GearImagesSection } from '@/components/gear/detail/GearImages'
import ComponentsList from '@/components/gear/detail/ComponentsList'
import ChainRotationSection from '@/components/gear/detail/ChainRotationSection'
import { bikeSetupFields, serializeSetupSection, serializeTires } from '@/components/gear/detail/bikeSetupFields'

// Valid tab values for URL-param sync.
type GearDetailTab = 'stammdaten' | 'geometry' | 'sports' | 'components' | 'setups' | 'wear'
const VALID_TABS: GearDetailTab[] = ['stammdaten', 'geometry', 'sports', 'components', 'setups', 'wear']

function isValidTab(v: string | null): v is GearDetailTab {
  return v !== null && (VALID_TABS as string[]).includes(v)
}

export default function GearDetailPage() {
  const { id } = useParams<{ id: string }>()
  const queryClient = useQueryClient()
  const { t } = useTranslation()
  const [editing, setEditing] = useState(false)
  const [searchParams, setSearchParams] = useSearchParams()

  const rawTab = searchParams.get('tab')
  const activeTab: GearDetailTab = isValidTab(rawTab) ? rawTab : 'stammdaten'

  function switchTab(tab: GearDetailTab) {
    setSearchParams(prev => {
      const next = new URLSearchParams(prev)
      if (tab === 'stammdaten') {
        next.delete('tab')
      } else {
        next.set('tab', tab)
      }
      return next
    })
  }

  const { data: gear, isLoading } = useQuery({
    queryKey: ['gear-detail', id],
    queryFn: () => fetchGearDetail(id!),
    enabled: !!id,
  })

  const { data: costSummary } = useQuery({
    queryKey: ['gear-costs', id],
    queryFn: () => getGearCosts(id!),
    enabled: !!id,
  })

  function cacheGear(updated: Gear) {
    queryClient.setQueryData(['gear-detail', id], updated)
    queryClient.invalidateQueries({ queryKey: ['gear'] })
  }

  const updateMutation = useMutation({
    mutationFn: (data: Partial<Gear>) => updateGear(id!, data),
    onSuccess: updated => {
      cacheGear(updated)
      setEditing(false)
    },
  })

  const statusMutation = useMutation({
    mutationFn: (status: GearStatus) => updateGearStatus(id!, status),
    onSuccess: cacheGear,
  })

  if (isLoading) {
    return (
      <div className="flex items-center justify-center h-64 text-neutral-400">{t('gearPages.common.loadingGear')}</div>
    )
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

  return (
    <div className="space-y-6">
      <Link
        to="/gear"
        className="inline-flex items-center gap-1 text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-200 transition-colors"
      >
        <span>&#8592;</span> {t('gearPages.detail.allGear')}
      </Link>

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
            activeTab={activeTab}
            focusComponentId={searchParams.get('component')}
            onTabChange={switchTab}
            onSportsSave={predicates => updateMutation.mutate({ applicable_sport_predicates: predicates })}
          />
        </>
      )}
    </div>
  )
}

// ── GearDetailTabs ───────────────────────────────────────────────────────────────

interface GearDetailTabsProps {
  gear: Gear
  costSummary: GearCostSummary | null
  activeTab: GearDetailTab
  focusComponentId: string | null
  onTabChange: (tab: GearDetailTab) => void
  onSportsSave: (predicates: GearDefaultSportPredicate[]) => void
}

function GearDetailTabs({
  gear,
  costSummary,
  activeTab,
  focusComponentId,
  onTabChange,
  onSportsSave,
}: GearDetailTabsProps) {
  const { t } = useTranslation()
  const { formatDistance, formatElevationGain, formatElevationLoss, options: unitOptions } = useUnitFormatters()
  const schema = getActiveSchema()
  const attrs = gearTypeAttributes(schema, gear.type)
  const hasGeometry = attrs.some(a => a.valueType === 'geometry' && a.subfields && a.subfields.length > 0)
  const isBike = gearTypeScope(schema, gear.type, gear.scope) === 'bike'
  const components = gear.components ?? []
  const hasComponentHierarchy = components.some(component => component.parent_component_id)
  const displayedTab = activeTab === 'setups' && !isBike ? 'components' : activeTab

  return (
    <Tabs value={displayedTab} onValueChange={v => onTabChange(v as GearDetailTab)}>
      <TabsList className="flex-wrap h-auto">
        <TabsTrigger value="stammdaten">{t('gearPages.detail.tabs.data')}</TabsTrigger>
        {hasGeometry && <TabsTrigger value="geometry">{t('gearPages.detail.tabs.geometry')}</TabsTrigger>}
        <TabsTrigger value="sports">{t('gearPages.detail.tabs.sports')}</TabsTrigger>
        <TabsTrigger value="components">{t('gearPages.components.title')}</TabsTrigger>
        {isBike && <TabsTrigger value="setups">{t('gearPages.setups.title')}</TabsTrigger>}
        <TabsTrigger value="wear">{t('gearPages.detail.tabs.wear')}</TabsTrigger>
      </TabsList>

      {/* Data tab: stats, notes, images, documents, costs */}
      <TabsContent value="stammdaten" className="space-y-6">
        {/* Descent is a lead metric for ski and downhill-MTB gear; keep it
            visible at the same level as ascent so neither hides in a sub-tab. */}
        <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-5 gap-4">
          <StatCard label={t('gearPages.metrics.distance')} value={formatDistance(gear.total_distance_m)} />
          <StatCard
            label={t('gearPages.metrics.elevationGain')}
            value={formatElevationGain(gear.total_elevation_gain_m) ?? '—'}
          />
          <StatCard
            label={t('gearPages.metrics.elevationLoss')}
            value={formatElevationLoss(gear.total_elevation_loss_m) ?? '—'}
          />
          <StatCard label={t('gearPages.metrics.time')} value={formatDuration(gear.total_time_s)} />
          <StatCard label={t('gearPages.metrics.activities')} value={String(gear.total_activities)} />
        </div>

        {gear.weight_g != null && (
          <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-4">
            <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
              {t('gearPages.form.weight')}
            </h3>
            <p className="text-sm text-neutral-600 dark:text-neutral-400">{gear.weight_g} g</p>
          </div>
        )}

        {gear.notes && (
          <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-4">
            <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
              {t('gearPages.form.notes')}
            </h3>
            <p className="text-sm text-neutral-600 dark:text-neutral-400 whitespace-pre-wrap">{gear.notes}</p>
          </div>
        )}

        <GearImagesSection gearId={gear.id} />
        <GearDocumentSection gearId={gear.id} />

        {costSummary && costSummary.total_cost > 0 && (
          <section className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-6 space-y-4">
            <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">{t('gearPages.costs.title')}</h2>
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
              <div>
                <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">{t('gearPages.costs.total')}</div>
                <div className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">
                  {costSummary.total_cost.toFixed(2)} {costSummary.currency}
                </div>
              </div>
              {costSummary.cost_per_km != null && (
                <div>
                  <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                    {t('gearPages.costs.perDistanceUnit', { unit: distanceInputUnit(unitOptions.units) })}
                  </div>
                  <div className="text-lg font-semibold text-neutral-700 dark:text-neutral-300">
                    {(unitOptions.units === 'imperial'
                      ? costSummary.cost_per_km * 1.609344
                      : costSummary.cost_per_km
                    ).toFixed(3)}{' '}
                    {costSummary.currency}/{distanceInputUnit(unitOptions.units)}
                  </div>
                </div>
              )}
              {costSummary.cost_per_hour != null && (
                <div>
                  <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                    {t('gearPages.costs.perHour')}
                  </div>
                  <div className="text-lg font-semibold text-neutral-700 dark:text-neutral-300">
                    {costSummary.cost_per_hour.toFixed(2)} {costSummary.currency}/h
                  </div>
                </div>
              )}
            </div>
          </section>
        )}
      </TabsContent>

      {/* Geometry tab: schema-driven subfield editor */}
      {hasGeometry && (
        <TabsContent value="geometry">
          <GearGeometryTab item={gear} schema={schema} onChange={() => {}} />
        </TabsContent>
      )}

      {/* Sport tab — applicable_sport_predicates editor */}
      <TabsContent value="sports">
        <GearSportsTab item={gear} onSave={onSportsSave} />
      </TabsContent>

      {/* Components tab: editable component list first.
          The read-only hierarchy is only useful when parent-child links exist. */}
      <TabsContent value="components" className="space-y-6">
        <section data-testid="components-crud">
          <ComponentsList
            gearId={gear.id}
            gearType={gear.type}
            components={components}
            focusComponentId={focusComponentId}
          />
        </section>
        {hasComponentHierarchy && (
          <section data-testid="components-hierarchy">
            <h3 className="text-sm font-medium text-neutral-500 dark:text-neutral-400 mb-2 uppercase tracking-wide">
              {t('gearPages.components.hierarchy')}
            </h3>
            <GearComponentsTab components={components} />
          </section>
        )}
      </TabsContent>

      {isBike && (
        <TabsContent value="setups">
          <BikeSetupsSection gearId={gear.id} />
        </TabsContent>
      )}

      {/* Wear tab: usage aggregates and service events placeholder */}
      <TabsContent value="wear" className="space-y-6">
        {isBike && <ChainRotationSection gearId={gear.id} components={components} />}
        <GearWearTab item={gear} />
      </TabsContent>
    </Tabs>
  )
}

// ── Stats Card ──────────────────────────────────────────────────────────────────

function StatCard({ label, value }: { label: string; value: string | null }) {
  return (
    <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
      <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">{label}</div>
      <div className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 tabular-nums">
        {value ?? '\u2014'}
      </div>
    </div>
  )
}

// ── Bike Setups ─────────────────────────────────────────────────────────────────

interface SetupSectionProps {
  label: string
  defaultOpen?: boolean
  children: React.ReactNode
}

function SetupSection({ label, defaultOpen = false, children }: SetupSectionProps) {
  const [open, setOpen] = useState(defaultOpen)
  return (
    <div className="border border-neutral-200 dark:border-neutral-800 rounded-lg">
      <button
        type="button"
        onClick={() => setOpen(!open)}
        className="w-full flex items-center justify-between px-3 py-2 text-sm font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 cursor-pointer"
      >
        {label}
        <svg
          className={`w-4 h-4 text-neutral-400 transition-transform ${open ? '' : '-rotate-90'}`}
          viewBox="0 0 20 20"
          fill="currentColor"
        >
          <path
            fillRule="evenodd"
            d="M5.23 7.21a.75.75 0 011.06.02L10 11.168l3.71-3.938a.75.75 0 111.08 1.04l-4.25 4.5a.75.75 0 01-1.08 0l-4.25-4.5a.75.75 0 01.02-1.06z"
            clipRule="evenodd"
          />
        </svg>
      </button>
      {open && <div className="px-3 pb-3 space-y-2">{children}</div>}
    </div>
  )
}

function SetupField({
  label,
  value,
  onChange,
  placeholder,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  placeholder?: string
}) {
  return (
    <label className="block">
      <span className="block text-xs text-neutral-500 mb-1">{label}</span>
      <input
        type="text"
        value={value}
        onChange={e => onChange(e.target.value)}
        placeholder={placeholder}
        className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
      />
    </label>
  )
}

function SelectField({
  label,
  value,
  onChange,
  options,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  options: Array<{ value: string; label: string }>
}) {
  return (
    <label className="block">
      <span className="block text-xs text-neutral-500 mb-1">{label}</span>
      <select
        value={value}
        onChange={e => onChange(e.target.value)}
        className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
      >
        {options.map(option => (
          <option key={option.value} value={option.value}>
            {option.label}
          </option>
        ))}
      </select>
    </label>
  )
}

function BikeSetupsSection({ gearId }: { gearId: string }) {
  const { t } = useTranslation()
  const { options: unitOptions } = useUnitFormatters()
  const queryClient = useQueryClient()
  const [creating, setCreating] = useState(false)
  const [editingId, setEditingId] = useState<string | null>(null)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [snapshotOpen, setSnapshotOpen] = useState(false)
  const [deleteConfirmId, setDeleteConfirmId] = useState<string | null>(null)

  const { data: setups } = useQuery({
    queryKey: ['bike-setups', gearId],
    queryFn: () => listBikeSetups(gearId),
  })

  // Keep selectedId in sync: default to active setup or first setup.
  const resolvedSelectedId = (() => {
    if (!setups || setups.length === 0) return null
    if (selectedId && setups.some(s => s.id === selectedId)) return selectedId
    const active = setups.find(s => s.is_active)
    return active ? active.id : setups[0].id
  })()

  const selectedSetup = setups?.find(s => s.id === resolvedSelectedId) ?? null

  const createMut = useMutation({
    mutationFn: (data: BikeSetupCreatePayload) => createBikeSetup(gearId, data),
    onSuccess: created => {
      queryClient.invalidateQueries({ queryKey: ['bike-setups', gearId] })
      setCreating(false)
      setSelectedId(created.id)
    },
  })

  const updateMut = useMutation({
    mutationFn: ({ id, data }: { id: string; data: BikeSetupUpdatePayload }) => updateBikeSetup(id, data),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['bike-setups', gearId] })
      setEditingId(null)
    },
  })

  const deleteMut = useMutation({
    mutationFn: deleteBikeSetup,
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['bike-setups', gearId] })
      setSelectedId(null)
      setDeleteConfirmId(null)
    },
  })

  const activateMut = useMutation({
    mutationFn: activateBikeSetup,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['bike-setups', gearId] }),
  })

  const canDelete = selectedSetup != null && (setups?.length ?? 0) > 1 && !selectedSetup.is_active

  if (!setups || setups.length === 0) {
    return (
      <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-4">
        <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 mb-3">
          {t('gearPages.setups.title')}
        </h2>
        {creating ? (
          <BikeSetupForm
            onSave={data => createMut.mutate(data)}
            onCancel={() => setCreating(false)}
            isSaving={createMut.isPending}
          />
        ) : (
          <div className="text-center py-4">
            <p className="text-sm text-neutral-400 mb-3">{t('gearPages.setups.empty')}</p>
            <button
              onClick={() => setCreating(true)}
              className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 cursor-pointer"
            >
              {t('gearPages.setups.new')}
            </button>
          </div>
        )}
      </div>
    )
  }

  return (
    <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-4">
      {/* Header row: dropdown + action buttons */}
      <div className="flex flex-wrap items-center gap-2 mb-4">
        <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 mr-1">
          {t('gearPages.setups.title')}
        </h2>

        {/* Setup selector dropdown */}
        <select
          value={resolvedSelectedId ?? ''}
          onChange={e => {
            setSelectedId(e.target.value)
            setEditingId(null)
            setSnapshotOpen(false)
          }}
          className="flex-1 min-w-0 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100 cursor-pointer"
          aria-label={t('gearPages.setups.choose')}
        >
          {setups.map(s => (
            <option key={s.id} value={s.id}>
              {s.is_active ? `✓ ${s.name} (${t('gearPages.status.active').toLocaleLowerCase()})` : s.name}
            </option>
          ))}
        </select>

        {/* Edit */}
        {editingId !== resolvedSelectedId && (
          <button
            onClick={() => setEditingId(resolvedSelectedId)}
            className="text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 cursor-pointer"
          >
            {t('gearPages.actions.edit')}
          </button>
        )}

        {/* + Neu */}
        {!creating && (
          <button
            onClick={() => {
              setCreating(true)
              setEditingId(null)
            }}
            className="text-xs text-accent-DEFAULT hover:text-accent-600 cursor-pointer"
          >
            {t('gearPages.setups.newShort')}
          </button>
        )}

        {/* Activate: only when not already active */}
        {selectedSetup && !selectedSetup.is_active && (
          <button
            onClick={() => activateMut.mutate(selectedSetup.id)}
            disabled={activateMut.isPending}
            className="text-xs text-emerald-500 hover:text-emerald-700 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {t('gearPages.statusActions.activate')}
          </button>
        )}

        {/* Delete: disabled when only setup or active */}
        {deleteConfirmId === resolvedSelectedId ? (
          <span className="flex items-center gap-1 text-xs">
            <span className="text-neutral-500">{t('gearPages.common.areYouSure')}</span>
            <button
              onClick={() => selectedSetup && deleteMut.mutate(selectedSetup.id)}
              disabled={deleteMut.isPending}
              className="text-rose-600 hover:text-rose-800 cursor-pointer disabled:opacity-50"
            >
              {t('gearPages.common.yes')}
            </button>
            <button
              onClick={() => setDeleteConfirmId(null)}
              className="text-neutral-500 hover:text-neutral-700 cursor-pointer"
            >
              {t('gearPages.common.no')}
            </button>
          </span>
        ) : (
          <button
            onClick={() => canDelete && setDeleteConfirmId(resolvedSelectedId)}
            disabled={!canDelete}
            title={
              !canDelete
                ? selectedSetup?.is_active
                  ? t('gearPages.setups.activeDeleteDisabled')
                  : t('gearPages.setups.minimumOne')
                : undefined
            }
            className="text-xs text-rose-500 hover:text-rose-700 cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed"
          >
            {t('gearPages.actions.delete')}
          </button>
        )}
      </div>

      {/* Create form */}
      {creating && (
        <div className="mb-4 rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
          <BikeSetupForm
            onSave={data => createMut.mutate(data)}
            onCancel={() => setCreating(false)}
            isSaving={createMut.isPending}
          />
        </div>
      )}

      {/* Detail panel for selected setup */}
      {selectedSetup && (
        <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
          {editingId === selectedSetup.id ? (
            <BikeSetupForm
              setup={selectedSetup}
              onSave={data => updateMut.mutate({ id: selectedSetup.id, data })}
              onCancel={() => setEditingId(null)}
              isSaving={updateMut.isPending}
            />
          ) : (
            <div className="space-y-2 text-sm">
              <div className="flex items-center gap-2">
                <span className="font-medium text-neutral-900 dark:text-neutral-100">{selectedSetup.name}</span>
                {selectedSetup.is_active && (
                  <span className="px-1.5 py-0.5 rounded text-xs font-medium bg-emerald-100 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-400">
                    {t('gearPages.status.active')}
                  </span>
                )}
              </div>

              {(selectedSetup.intended_use || selectedSetup.rider_weight_kg) && (
                <div className="text-xs text-neutral-500 dark:text-neutral-400 flex gap-3">
                  {selectedSetup.intended_use && (
                    <span>{t('gearPages.setups.intendedUseValue', { value: selectedSetup.intended_use })}</span>
                  )}
                  {selectedSetup.rider_weight_kg && (
                    <span>
                      {t('gearPages.setups.riderWeightValue', {
                        value: formatWeight(selectedSetup.rider_weight_kg, unitOptions),
                      })}
                    </span>
                  )}
                </div>
              )}

              {/* JSONB section tags */}
              <div className="flex flex-wrap gap-1.5">
                {selectedSetup.suspension_front && <SetupTag label={t('gearPages.setups.frontSuspension')} />}
                {selectedSetup.suspension_rear && <SetupTag label={t('gearPages.setups.rearSuspension')} />}
                {selectedSetup.tires && <SetupTag label={t('gearPages.setups.tires')} />}
                {selectedSetup.contact_points && <SetupTag label={t('gearPages.setups.contactPoints')} />}
                {selectedSetup.brakes && <SetupTag label={t('gearPages.setups.brakes')} />}
                {selectedSetup.drivetrain && <SetupTag label={t('gearPages.setups.drivetrain')} />}
              </div>

              {/* Component snapshot section */}
              {selectedSetup.component_snapshot && (
                <div className="mt-2">
                  <button
                    type="button"
                    onClick={() => setSnapshotOpen(o => !o)}
                    className="flex items-center gap-1 text-xs text-neutral-600 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 cursor-pointer"
                    aria-expanded={snapshotOpen}
                  >
                    <span>{snapshotOpen ? '▼' : '▶'}</span>
                    <span>
                      {t('gearPages.setups.snapshotComponents', {
                        count: selectedSetup.component_snapshot.components.length,
                      })}
                    </span>
                  </button>
                  {snapshotOpen && (
                    <div className="mt-1.5 rounded-lg border border-neutral-100 dark:border-neutral-800 p-2 space-y-1">
                      <p
                        className="text-xs text-neutral-500 dark:text-neutral-400 flex items-start gap-1"
                        role="note"
                        aria-label={t('gearPages.setups.snapshotNote')}
                      >
                        <span>ℹ</span>
                        <span>{t('gearPages.setups.snapshotNote')}</span>
                      </p>
                      <ul className="space-y-0.5">
                        {selectedSetup.component_snapshot.components.map(c => (
                          <li key={c.id} className="text-xs text-neutral-700 dark:text-neutral-300">
                            <span className="font-medium">{c.name}</span>
                            <span className="text-neutral-500 dark:text-neutral-500"> · {c.type}</span>
                            {(c.brand || c.model) && (
                              <span className="text-neutral-500 dark:text-neutral-500">
                                {' · '}
                                {[c.brand, c.model].filter(Boolean).join(' ')}
                              </span>
                            )}
                          </li>
                        ))}
                      </ul>
                    </div>
                  )}
                </div>
              )}

              {selectedSetup.notes && (
                <p className="text-xs text-neutral-500 dark:text-neutral-400 italic">{selectedSetup.notes}</p>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  )
}

function SetupTag({ label }: { label: string }) {
  return (
    <span className="px-1.5 py-0.5 rounded text-xs bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400">
      {label}
    </span>
  )
}

function BikeSetupForm({
  setup,
  onSave,
  onCancel,
  isSaving,
}: {
  setup?: BikeSetup
  onSave: (data: BikeSetupCreatePayload | BikeSetupUpdatePayload) => void
  onCancel: () => void
  isSaving?: boolean
}) {
  const { t } = useTranslation()
  const [name, setName] = useState(setup?.name ?? '')
  const [riderWeight, setRiderWeight] = useState(setup?.rider_weight_kg?.toString() ?? '')
  const [intendedUse, setIntendedUse] = useState(setup?.intended_use ?? '')
  const [notes, setNotes] = useState(setup?.notes ?? '')
  const [isActive, setIsActive] = useState(setup?.is_active ?? false)
  const [captureComponents, setCaptureComponents] = useState(false)

  // A refetch must not change the unit associated with a width already in the draft.
  const [initialTires] = useState(setup?.tires)
  const [fields, setFields] = useState(() => bikeSetupFields(setup))
  function field<S extends keyof typeof fields>(section: S, key: keyof (typeof fields)[S]) {
    return {
      value: fields[section][key],
      onChange: (value: string) => setFields(prev => ({ ...prev, [section]: { ...prev[section], [key]: value } })),
    }
  }

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (!name.trim()) return

    onSave({
      name: name.trim(),
      rider_weight_kg: riderWeight ? parseFloat(riderWeight) : null,
      intended_use: intendedUse.trim() || null,
      notes: notes.trim() || null,
      is_active: isActive,
      // On update, false deletes the snapshot. Only request a fresh capture when selected.
      ...(setup && !captureComponents ? {} : { capture_components: captureComponents }),
      suspension_front: serializeSetupSection(fields.suspension_front),
      suspension_rear: serializeSetupSection(fields.suspension_rear),
      tires: serializeTires(fields.tires, initialTires),
      contact_points: serializeSetupSection(fields.contact_points),
      brakes: serializeSetupSection(fields.brakes),
      drivetrain: serializeSetupSection(fields.drivetrain),
    })
  }

  return (
    <form onSubmit={handleSubmit} className="space-y-3 mb-4">
      <div className="grid grid-cols-2 gap-3">
        <div className="col-span-2">
          <label className="block text-xs text-neutral-500 mb-1">{t('gearPages.form.nameRequired')}</label>
          <input
            type="text"
            value={name}
            onChange={e => setName(e.target.value)}
            required
            placeholder={t('gearPages.setups.placeholders.name')}
            className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
          />
        </div>
        <SetupField
          label={t('gearPages.setups.riderWeightKg')}
          value={riderWeight}
          onChange={setRiderWeight}
          placeholder="75"
        />
        <SetupField
          label={t('gearPages.setups.intendedUse')}
          value={intendedUse}
          onChange={setIntendedUse}
          placeholder={t('gearPages.setups.placeholders.intendedUse')}
        />
      </div>

      <SetupSection label={t('gearPages.setups.frontSuspension')}>
        <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
          <SetupField
            label={t('gearPages.setups.travelMm')}
            {...field('suspension_front', 'travel_mm')}
            placeholder="150"
          />
          <SetupField
            label={t('gearPages.setups.pressurePsi')}
            {...field('suspension_front', 'pressure_psi')}
            placeholder="65"
          />
          <SetupField
            label={t('gearPages.setups.sagPercent')}
            {...field('suspension_front', 'sag_pct')}
            placeholder="25"
          />
          <SetupField label={t('gearPages.setups.lsrClicks')} {...field('suspension_front', 'lsr')} placeholder="8" />
          <SetupField label={t('gearPages.setups.hsrClicks')} {...field('suspension_front', 'hsr')} placeholder="3" />
          <SetupField label={t('gearPages.setups.lscClicks')} {...field('suspension_front', 'lsc')} placeholder="5" />
          <SetupField label={t('gearPages.setups.hscClicks')} {...field('suspension_front', 'hsc')} placeholder="2" />
        </div>
      </SetupSection>

      <SetupSection label={t('gearPages.setups.rearSuspension')}>
        <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
          <SetupField
            label={t('gearPages.setups.travelMm')}
            {...field('suspension_rear', 'travel_mm')}
            placeholder="140"
          />
          <SetupField
            label={t('gearPages.setups.pressurePsi')}
            {...field('suspension_rear', 'pressure_psi')}
            placeholder="180"
          />
          <SetupField
            label={t('gearPages.setups.sagPercent')}
            {...field('suspension_rear', 'sag_pct')}
            placeholder="30"
          />
          <SetupField label={t('gearPages.setups.lsrClicks')} {...field('suspension_rear', 'lsr')} placeholder="6" />
          <SetupField label={t('gearPages.setups.hsrClicks')} {...field('suspension_rear', 'hsr')} placeholder="2" />
          <SetupField label={t('gearPages.setups.lscClicks')} {...field('suspension_rear', 'lsc')} placeholder="4" />
          <SetupField label={t('gearPages.setups.hscClicks')} {...field('suspension_rear', 'hsc')} placeholder="1" />
          <SelectField
            label={t('gearPages.setups.flipchipPosition')}
            {...field('suspension_rear', 'flipchip_position')}
            options={[
              { value: '', label: t('gearPages.common.notSet') },
              { value: 'high', label: t('gearPages.setups.flipchip.high') },
              { value: 'low', label: t('gearPages.setups.flipchip.low') },
            ]}
          />
        </div>
      </SetupSection>

      <SetupSection label={t('gearPages.setups.tires')}>
        <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
          <SetupField
            label={t('gearPages.setups.frontModel')}
            {...field('tires', 'front_model')}
            placeholder="Maxxis Minion DHF"
          />
          <SetupField
            label={t('gearPages.setups.frontWidthIn')}
            {...field('tires', 'front_width_in')}
            placeholder="2.5"
          />
          <SetupField
            label={t('gearPages.setups.frontPressureBar')}
            {...field('tires', 'front_pressure_bar')}
            placeholder="1.7"
          />
          <SetupField
            label={t('gearPages.setups.rearModel')}
            {...field('tires', 'rear_model')}
            placeholder="Maxxis Dissector"
          />
          <SetupField
            label={t('gearPages.setups.rearWidthIn')}
            {...field('tires', 'rear_width_in')}
            placeholder="2.4"
          />
          <SetupField
            label={t('gearPages.setups.rearPressureBar')}
            {...field('tires', 'rear_pressure_bar')}
            placeholder="1.8"
          />
        </div>
      </SetupSection>

      <SetupSection label={t('gearPages.setups.contactPoints')}>
        <div className="grid grid-cols-2 gap-2">
          <SetupField
            label={t('gearPages.setups.saddleHeightMm')}
            {...field('contact_points', 'saddle_height_mm')}
            placeholder="720"
          />
          <SetupField
            label={t('gearPages.setups.saddleModel')}
            {...field('contact_points', 'saddle_model')}
            placeholder="Ergon SM Sport"
          />
          <SetupField
            label={t('gearPages.setups.stemLengthMm')}
            {...field('contact_points', 'stem_length_mm')}
            placeholder="50"
          />
          <SetupField
            label={t('gearPages.setups.handlebarWidthMm')}
            {...field('contact_points', 'handlebar_width_mm')}
            placeholder="780"
          />
        </div>
      </SetupSection>

      <SetupSection label={t('gearPages.setups.brakes')}>
        <div className="grid grid-cols-2 gap-2">
          <SetupField
            label={t('gearPages.setups.frontPadType')}
            {...field('brakes', 'front_pad_type')}
            placeholder={t('gearPages.setups.placeholders.padType')}
          />
          <SetupField
            label={t('gearPages.setups.frontRotorMm')}
            {...field('brakes', 'front_rotor_mm')}
            placeholder="203"
          />
          <SetupField
            label={t('gearPages.setups.rearPadType')}
            {...field('brakes', 'rear_pad_type')}
            placeholder={t('gearPages.setups.placeholders.padType')}
          />
          <SetupField
            label={t('gearPages.setups.rearRotorMm')}
            {...field('brakes', 'rear_rotor_mm')}
            placeholder="180"
          />
        </div>
      </SetupSection>

      <SetupSection label={t('gearPages.setups.drivetrain')}>
        <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
          <SetupField label={t('gearPages.setups.chainring')} {...field('drivetrain', 'chainring')} placeholder="32T" />
          <SetupField
            label={t('gearPages.setups.cassette')}
            {...field('drivetrain', 'cassette')}
            placeholder="10-52T"
          />
          <SetupField
            label={t('gearPages.setups.chainLengthLinks')}
            {...field('drivetrain', 'chain_length')}
            placeholder="116"
          />
        </div>
      </SetupSection>

      <div>
        <label className="block text-xs text-neutral-500 mb-1">{t('gearPages.form.notes')}</label>
        <input
          type="text"
          value={notes}
          onChange={e => setNotes(e.target.value)}
          placeholder={t('gearPages.setups.placeholders.notes')}
          className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
        />
      </div>

      <label className="flex items-center gap-2 cursor-pointer">
        <input
          type="checkbox"
          checked={isActive}
          onChange={e => setIsActive(e.target.checked)}
          className="w-3.5 h-3.5 rounded border-neutral-300 dark:border-neutral-600 text-accent-DEFAULT focus:ring-accent-DEFAULT"
        />
        <span className="text-sm text-neutral-700 dark:text-neutral-300">{t('gearPages.setups.setActive')}</span>
      </label>

      <label className="flex items-start gap-2 cursor-pointer">
        <input
          type="checkbox"
          checked={captureComponents}
          onChange={e => setCaptureComponents(e.target.checked)}
          className="mt-0.5 w-3.5 h-3.5 rounded border-neutral-300 dark:border-neutral-600 text-accent-DEFAULT focus:ring-accent-DEFAULT"
        />
        <span className="text-sm text-neutral-700 dark:text-neutral-300">
          {t('gearPages.setups.captureComponents')}{' '}
          <span
            className="inline-block align-[-2px] text-neutral-400 cursor-help"
            title={t('gearPages.setups.captureComponentsHelp')}
            aria-label={t('gearPages.setups.captureComponentsHelp')}
          >
            <CircleHelp aria-hidden="true" size={14} />
          </span>
        </span>
      </label>

      <div className="flex gap-2 justify-end">
        <button
          type="button"
          onClick={onCancel}
          className="px-3 py-1.5 rounded-lg text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer"
        >
          {t('gearPages.actions.cancel')}
        </button>
        <button
          type="submit"
          disabled={isSaving || !name.trim()}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
        >
          {isSaving ? t('gearPages.actions.saving') : t('gearPages.actions.save')}
        </button>
      </div>
    </form>
  )
}
