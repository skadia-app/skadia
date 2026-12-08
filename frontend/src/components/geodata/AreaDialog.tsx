// "Region hinzufügen" and, prefilled, "Funktionen ändern": region choice,
// features with presets and requirements, automatic updates, categories as
// an expert option, and the plan of the change ("Was passiert").
import { useId, useMemo, useState } from 'react'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ChevronDown, ChevronRight, X } from 'lucide-react'
import { ModalShell } from '@/components/ui/ModalShell'
import ConfirmModal from '@/components/ConfirmModal'
import { useDebounce } from '@/lib/useDebounce'
import { useToast } from '@/lib/toast'
import {
  GEODATA_AREAS_KEY,
  GEODATA_CATALOG_KEY,
  GEODATA_PLAN_KEY,
  GEODATA_STORAGE_KEY,
  type CreateGeoAreaRequest,
  type GeoArea,
  type GeoCatalogEntry,
  type GeoDefaults,
  type GeoFeature,
  type GeoPlanChange,
  type UpdateGeoAreaRequest,
  createGeoArea,
  dependentsOf,
  fetchGeodataCatalog,
  planGeodataChanges,
  sortFeatures,
  updateGeoArea,
  withRequirements,
} from '@/api/geodata'
import PlanPreview from './PlanPreview'
import {
  type CategoryGroup,
  categoryGroup,
  categoryImpacts,
  categoryLabel,
  categoryUseLabel,
  featureHelp,
  featureLabel,
  formatBytes,
  geodataApiErrorText,
} from './geodataLabels'

/** Delay between the last change in the dialog and the plan request. */
export const PLAN_DEBOUNCE_MS = 500

const CATEGORY_GROUPS: CategoryGroup[] = ['pois', 'ways', 'areas']

const inputClass =
  'rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-neutral-900 dark:text-neutral-100'
const presetClass =
  'px-2.5 py-1 rounded-md text-xs font-medium border border-neutral-300 dark:border-neutral-700 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed'

export interface AreaDialogProps {
  mode: 'add' | 'edit'
  /** The area to edit (mode `edit`). */
  area?: GeoArea
  /** Existing areas: their names label plan lines. */
  areas: GeoArea[]
  /** Features this server offers, in canonical order. */
  offered: GeoFeature[]
  /** Server standard for new areas, already restricted to the offered features. */
  defaults: GeoDefaults | undefined
  /** Every import category of the running version. */
  allCategories: readonly string[]
  onClose: () => void
}

interface Preset {
  key: 'all' | 'analysis' | 'routing'
  features: GeoFeature[]
  autoUpdate?: boolean
}

function presetsFor(offered: GeoFeature[], defaults: GeoDefaults | undefined): Preset[] {
  const restrict = (fs: GeoFeature[]) => sortFeatures(fs.filter(f => offered.includes(f)))
  const standard = restrict(withRequirements(defaults?.features ?? offered))
  return [
    {
      key: 'all',
      // A standard without any offered feature falls back to everything offered.
      features: standard.length > 0 ? standard : sortFeatures(offered),
      autoUpdate: defaults?.auto_update ?? true,
    },
    { key: 'analysis', features: restrict(['osm_data', 'elevation']), autoUpdate: false },
    { key: 'routing', features: restrict(['routing_brouter']) },
  ]
}

function sameSet(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every(x => b.includes(x))
}

export default function AreaDialog({ mode, area, areas, offered, defaults, allCategories, onClose }: AreaDialogProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const titleId = useId()
  const searchId = useId()
  const continentId = useId()
  const autoId = useId()
  const allCatsId = useId()

  const presets = useMemo(() => presetsFor(offered, defaults), [offered, defaults])
  const initialCategories = area && area.categories.length > 0 ? area.categories : null

  const [regionId, setRegionId] = useState<string | null>(null)
  const [search, setSearch] = useState('')
  const [continent, setContinent] = useState('')
  const [features, setFeatures] = useState<GeoFeature[]>(() =>
    area ? sortFeatures(area.features) : presets[0].features,
  )
  const [autoUpdate, setAutoUpdate] = useState<boolean>(() =>
    area ? area.auto_update : (presets[0].autoUpdate ?? true),
  )
  const [explicitCategories, setExplicitCategories] = useState<string[] | null>(initialCategories)
  const [showCategories, setShowCategories] = useState(initialCategories !== null)
  const [ignoreDisk, setIgnoreDisk] = useState(false)
  const [confirmRemoveOSM, setConfirmRemoveOSM] = useState(false)
  const [submitError, setSubmitError] = useState<string | null>(null)

  const { data: catalog, isLoading: catalogLoading } = useQuery({
    queryKey: GEODATA_CATALOG_KEY,
    queryFn: fetchGeodataCatalog,
    enabled: mode === 'add',
  })

  const continents = useMemo(
    () => [...new Set((catalog ?? []).map(c => c.continent))].sort((a, b) => a.localeCompare(b)),
    [catalog],
  )
  const visibleRegions = useMemo(() => {
    const q = search.trim().toLocaleLowerCase()
    return (catalog ?? [])
      .filter(c => !continent || c.continent === continent)
      .filter(c => !q || c.label.toLocaleLowerCase().includes(q) || c.id.includes(q))
      .sort((a, b) => a.label.localeCompare(b.label))
  }, [catalog, continent, search])
  const selectedRegion: GeoCatalogEntry | undefined = catalog?.find(c => c.id === regionId)

  const listedFeatures = sortFeatures([...offered, ...(area?.features ?? [])])
  const hasOSM = features.includes('osm_data')
  const removesOSM = mode === 'edit' && !!area?.features.includes('osm_data') && !hasOSM

  // ── Request bodies and the plan of the change ──
  const categoriesValue = explicitCategories ?? []
  const createBody: CreateGeoAreaRequest | null =
    mode === 'add' && regionId
      ? {
          kind: 'catalog',
          region_id: regionId,
          features,
          auto_update: autoUpdate,
          ...(explicitCategories ? { categories: explicitCategories } : {}),
        }
      : null
  const patchBody: UpdateGeoAreaRequest = {}
  if (mode === 'edit' && area) {
    if (!sameSet(features, area.features)) patchBody.features = features
    const storedAll = area.categories.length === 0
    const nowAll = explicitCategories === null
    if (storedAll !== nowAll || (!nowAll && !sameSet(categoriesValue, area.categories))) {
      patchBody.categories = categoriesValue
    }
    if (autoUpdate !== area.auto_update) patchBody.auto_update = autoUpdate
  }
  const hasChanges = mode === 'add' ? createBody !== null : Object.keys(patchBody).length > 0
  // Only feature and category changes cause work; automatic updates alone need no plan.
  const planNeeded =
    mode === 'add' ? createBody !== null : patchBody.features !== undefined || patchBody.categories !== undefined
  const changes: GeoPlanChange[] = !planNeeded
    ? []
    : mode === 'add' && createBody
      ? [{ op: 'add', id: createBody.region_id, area: createBody }]
      : area
        ? [{ op: 'update', id: area.id, area: patchBody }]
        : []
  const changesKey = JSON.stringify(changes)
  const debouncedKey = useDebounce(changesKey, PLAN_DEBOUNCE_MS)
  const planQuery = useQuery({
    queryKey: [...GEODATA_PLAN_KEY, debouncedKey],
    queryFn: () => planGeodataChanges(JSON.parse(debouncedKey) as GeoPlanChange[]),
    enabled: planNeeded && debouncedKey === changesKey,
    placeholderData: keepPreviousData,
    staleTime: 0,
    gcTime: 0,
  })
  const planCurrent = planNeeded && debouncedKey === changesKey && !planQuery.isFetching && !planQuery.isPlaceholderData
  const plan = planNeeded ? planQuery.data : undefined
  const planBlocks = planCurrent && plan !== undefined && !plan.ok && !ignoreDisk
  const planPending = planNeeded && !planCurrent && !planQuery.isError

  const saveMutation = useMutation({
    mutationFn: async () => {
      const override = plan && !plan.ok && ignoreDisk ? { ignore_disk_check: true } : {}
      if (mode === 'add') {
        if (!createBody) throw new Error('no region')
        return createGeoArea({ ...createBody, ...override })
      }
      if (!area) throw new Error('no area')
      return updateGeoArea(area.id, { ...patchBody, ...(planNeeded ? override : {}) }, removesOSM)
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: GEODATA_AREAS_KEY })
      queryClient.invalidateQueries({ queryKey: GEODATA_CATALOG_KEY })
      queryClient.invalidateQueries({ queryKey: GEODATA_STORAGE_KEY })
      addToast({
        type: 'success',
        title: mode === 'add' ? t('geodata.dialog.added') : t('geodata.dialog.saved'),
      })
      onClose()
    },
    onError: err => {
      setConfirmRemoveOSM(false)
      setSubmitError(geodataApiErrorText(err))
    },
  })

  function applyPreset(p: Preset) {
    setFeatures(p.features)
    if (p.autoUpdate !== undefined) setAutoUpdate(p.autoUpdate)
  }

  function toggleFeature(f: GeoFeature, checked: boolean) {
    setFeatures(prev => (checked ? withRequirements([...prev, f]) : prev.filter(x => x !== f)))
  }

  function toggleCategory(id: string, checked: boolean) {
    setExplicitCategories(prev => {
      const base = prev ?? [...allCategories]
      const next = checked ? [...base, id] : base.filter(c => c !== id)
      return allCategories.filter(c => next.includes(c))
    })
  }

  function submit() {
    setSubmitError(null)
    if (removesOSM && !confirmRemoveOSM) {
      setConfirmRemoveOSM(true)
      return
    }
    saveMutation.mutate()
  }

  const areaLabel = (id: string) => areas.find(a => a.id === id)?.label ?? catalog?.find(c => c.id === id)?.label ?? id
  const selectedCats = explicitCategories ?? [...allCategories]
  const impacts = explicitCategories ? categoryImpacts(selectedCats, features, allCategories) : []
  const canSubmit =
    hasChanges &&
    features.length > 0 &&
    (mode === 'edit' || regionId !== null) &&
    !(hasOSM && explicitCategories !== null && explicitCategories.length === 0) &&
    !planBlocks &&
    !planPending &&
    !saveMutation.isPending

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-2xl" ariaLabelledBy={titleId} className="w-[95vw]">
      <div className="flex max-h-[85vh] flex-col gap-4">
        <div className="flex items-start justify-between gap-3">
          <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
            {mode === 'add' ? t('geodata.dialog.addTitle') : t('geodata.dialog.editTitle', { label: area?.label })}
          </h2>
          <button
            type="button"
            onClick={onClose}
            aria-label={t('common.close')}
            className="rounded p-1 text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 cursor-pointer"
          >
            <X size={16} aria-hidden="true" />
          </button>
        </div>

        <div className="space-y-5 overflow-y-auto pr-1">
          {mode === 'add' && (
            <fieldset className="space-y-2">
              <legend className="text-sm font-medium text-neutral-800 dark:text-neutral-200 mb-2">
                {t('geodata.dialog.region')}
              </legend>
              <div className="flex flex-wrap gap-2">
                <label htmlFor={searchId} className="sr-only">
                  {t('geodata.dialog.search')}
                </label>
                <input
                  id={searchId}
                  type="search"
                  value={search}
                  onChange={e => setSearch(e.target.value)}
                  placeholder={t('geodata.dialog.searchPlaceholder')}
                  className={`${inputClass} flex-1 min-w-40`}
                />
                <label htmlFor={continentId} className="sr-only">
                  {t('geodata.dialog.continent')}
                </label>
                <select
                  id={continentId}
                  value={continent}
                  onChange={e => setContinent(e.target.value)}
                  className={inputClass}
                >
                  <option value="">{t('geodata.dialog.allContinents')}</option>
                  {continents.map(c => (
                    <option key={c} value={c}>
                      {c}
                    </option>
                  ))}
                </select>
              </div>
              <div className="max-h-48 overflow-y-auto rounded-md border border-neutral-200 dark:border-neutral-800">
                {catalogLoading ? (
                  <p className="p-3 text-xs text-neutral-500">{t('geodata.dialog.catalogLoading')}</p>
                ) : visibleRegions.length === 0 ? (
                  <p className="p-3 text-xs text-neutral-500">{t('geodata.dialog.noRegions')}</p>
                ) : (
                  <ul>
                    {visibleRegions.map(r => (
                      <li key={r.id}>
                        <label
                          className={`flex items-center justify-between gap-3 px-3 py-1.5 text-sm ${
                            r.installed
                              ? 'text-neutral-400 dark:text-neutral-500'
                              : 'cursor-pointer hover:bg-neutral-50 dark:hover:bg-neutral-800/60'
                          } ${regionId === r.id ? 'bg-neutral-100 dark:bg-neutral-800' : ''}`}
                        >
                          <span className="flex items-center gap-2">
                            <input
                              type="radio"
                              name="geodata-region"
                              value={r.id}
                              checked={regionId === r.id}
                              disabled={r.installed}
                              onChange={() => setRegionId(r.id)}
                            />
                            {r.label}
                            {r.installed && (
                              <span className="text-xs text-neutral-500 dark:text-neutral-400">
                                {t('geodata.dialog.installed')}
                              </span>
                            )}
                          </span>
                          <span className="text-xs tabular-nums text-neutral-500 dark:text-neutral-400">
                            {formatBytes(r.size_mb * 1024 * 1024)}
                          </span>
                        </label>
                      </li>
                    ))}
                  </ul>
                )}
              </div>
              {selectedRegion && (
                <p className="text-xs text-neutral-600 dark:text-neutral-400">
                  {t('geodata.dialog.selected', { label: selectedRegion.label })}
                </p>
              )}
            </fieldset>
          )}

          <fieldset className="space-y-2">
            <legend className="text-sm font-medium text-neutral-800 dark:text-neutral-200 mb-2">
              {t('geodata.dialog.features')}
            </legend>
            <div className="flex flex-wrap gap-2">
              {presets.map(p => (
                <button
                  key={p.key}
                  type="button"
                  className={presetClass}
                  disabled={p.features.length === 0}
                  onClick={() => applyPreset(p)}
                >
                  {t(`geodata.presets.${p.key}`)}
                </button>
              ))}
            </div>
            {offered.length === 0 && <p className="text-xs text-amber-700">{t('geodata.dialog.noFeatureOffered')}</p>}
            <ul className="space-y-1.5">
              {listedFeatures.map(f => {
                const dependents = dependentsOf(f, features)
                const locked = features.includes(f) && dependents.length > 0
                const notOffered = !offered.includes(f)
                const help = featureHelp(f)
                return (
                  <li key={f}>
                    <label className="flex items-start gap-2 text-sm text-neutral-800 dark:text-neutral-200">
                      <input
                        type="checkbox"
                        className="mt-1"
                        checked={features.includes(f)}
                        disabled={locked || (notOffered && !features.includes(f))}
                        onChange={e => toggleFeature(f, e.target.checked)}
                      />
                      <span>
                        {featureLabel(f)}
                        {help && <span className="block text-xs text-neutral-500 dark:text-neutral-400">{help}</span>}
                        {locked && (
                          <span className="block text-xs text-neutral-500 dark:text-neutral-400">
                            {t('geodata.dialog.requiredBy', {
                              features: dependents.map(featureLabel).join(', '),
                            })}
                          </span>
                        )}
                        {notOffered && (
                          <span className="block text-xs text-amber-700 dark:text-amber-400">
                            {t('geodata.dialog.notOffered')}
                          </span>
                        )}
                      </span>
                    </label>
                  </li>
                )
              })}
            </ul>
            {removesOSM && (
              <p role="alert" className="text-xs text-red-700 dark:text-red-400">
                {t('geodata.dialog.removesMapData')}
              </p>
            )}
          </fieldset>

          <div className="flex items-center gap-2 text-sm text-neutral-800 dark:text-neutral-200">
            <input id={autoId} type="checkbox" checked={autoUpdate} onChange={e => setAutoUpdate(e.target.checked)} />
            <label htmlFor={autoId}>{t('geodata.dialog.autoUpdate')}</label>
          </div>

          {hasOSM && (
            <div>
              <button
                type="button"
                className="flex items-center gap-1 text-sm font-medium text-neutral-700 dark:text-neutral-300 cursor-pointer"
                aria-expanded={showCategories}
                onClick={() => setShowCategories(s => !s)}
              >
                {showCategories ? (
                  <ChevronDown size={14} aria-hidden="true" />
                ) : (
                  <ChevronRight size={14} aria-hidden="true" />
                )}
                {t('geodata.dialog.advancedCategories')}
              </button>
              {showCategories && (
                <div className="mt-2 space-y-3 pl-5">
                  <div className="flex items-center gap-2 text-sm">
                    <input
                      id={allCatsId}
                      type="checkbox"
                      checked={explicitCategories === null}
                      onChange={e => setExplicitCategories(e.target.checked ? null : [...allCategories])}
                    />
                    <label htmlFor={allCatsId}>{t('geodata.dialog.allCategories')}</label>
                  </div>
                  {explicitCategories !== null && (
                    <>
                      <p className="text-xs text-neutral-500 dark:text-neutral-400">
                        {t('geodata.categoriesCount', {
                          count: explicitCategories.length,
                          total: allCategories.length,
                        })}
                      </p>
                      {CATEGORY_GROUPS.map(g => {
                        const ids = allCategories.filter(c => categoryGroup(c) === g)
                        if (ids.length === 0) return null
                        return (
                          <fieldset key={g}>
                            <legend className="text-xs font-semibold uppercase tracking-wide text-neutral-500 dark:text-neutral-400">
                              {t(`geodata.categoryGroups.${g}`)}
                            </legend>
                            <div className="mt-1 grid grid-cols-2 sm:grid-cols-3 gap-x-3 gap-y-1">
                              {ids.map(c => (
                                <label key={c} className="flex items-center gap-1.5 text-sm">
                                  <input
                                    type="checkbox"
                                    checked={selectedCats.includes(c)}
                                    onChange={e => toggleCategory(c, e.target.checked)}
                                  />
                                  {categoryLabel(c)}
                                </label>
                              ))}
                            </div>
                          </fieldset>
                        )
                      })}
                      {explicitCategories.length === 0 && (
                        <p role="alert" className="text-xs text-red-700 dark:text-red-400">
                          {t('geodata.dialog.noCategory')}
                        </p>
                      )}
                      {impacts.map(i => (
                        <p key={i.use} className="text-xs text-amber-700 dark:text-amber-400">
                          {t('geodata.dialog.categoryImpact', {
                            use: categoryUseLabel(i.use),
                            categories: i.missing.map(categoryLabel).join(', '),
                          })}
                        </p>
                      ))}
                    </>
                  )}
                </div>
              )}
            </div>
          )}

          <section aria-labelledby={`${titleId}-plan`} className="rounded-lg bg-neutral-50 dark:bg-neutral-800/40 p-3">
            <h3 id={`${titleId}-plan`} className="text-sm font-medium text-neutral-800 dark:text-neutral-200 mb-1.5">
              {t('geodata.plan.title')}
            </h3>
            {planNeeded ? (
              <PlanPreview
                plan={plan}
                loading={planPending}
                error={planQuery.isError}
                areaLabel={areaLabel}
                ignoreDisk={ignoreDisk}
                onIgnoreDiskChange={setIgnoreDisk}
              />
            ) : (
              <p className="text-xs text-neutral-500 dark:text-neutral-400">
                {mode === 'add' ? t('geodata.dialog.chooseRegion') : t('geodata.plan.noWork')}
              </p>
            )}
          </section>

          {submitError && (
            <p role="alert" className="text-sm text-red-700 dark:text-red-400">
              {submitError}
            </p>
          )}
        </div>

        <div className="flex justify-end gap-2 border-t border-neutral-200 dark:border-neutral-800 pt-3">
          <button
            type="button"
            onClick={onClose}
            className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800"
          >
            {t('common.cancel')}
          </button>
          <button
            type="button"
            onClick={submit}
            disabled={!canSubmit}
            className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {mode === 'add' ? t('geodata.dialog.add') : t('geodata.dialog.save')}
          </button>
        </div>
      </div>

      {confirmRemoveOSM && area && (
        <ConfirmModal
          title={t('geodata.removeOSM.title', { label: area.label })}
          message={t('geodata.removeOSM.message')}
          confirmLabel={t('geodata.removeOSM.confirm')}
          isPending={saveMutation.isPending}
          onConfirm={() => saveMutation.mutate()}
          onClose={() => setConfirmRemoveOSM(false)}
        />
      )}
    </ModalShell>
  )
}
