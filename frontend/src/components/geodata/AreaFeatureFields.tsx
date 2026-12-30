import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronDown, ChevronRight } from 'lucide-react'
import { GEO_OFFLINE_DETAILS, dependentsOf, type GeoFeature, type GeoBRouterMode } from '@/api/geodata'
import { fmtKnownBytes } from '@/lib/format'
import {
  categoryGroup,
  categoryImpacts,
  categoryLabel,
  categoryUseLabel,
  featureHelp,
  featureLabel,
  type CategoryGroup,
} from './geodataLabels'
import type { AreaDialogOptions } from './useAreaDialogOptions'

export const areaInputClass =
  'rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-neutral-900 dark:text-neutral-100'

interface OfflineDetailSelectProps {
  value: number
  onChange: (zoom: number) => void
  /** Size per detail level in bytes; a level without a figure shows no size. */
  sizes?: Record<number, number> | null
}

/** Detail level of the offline map with the size of every level where it is known. */
export function OfflineDetailSelect({ value, onChange, sizes }: OfflineDetailSelectProps) {
  const { t } = useTranslation()
  const id = useId()
  const options = [...new Set([...GEO_OFFLINE_DETAILS, value])].sort((a, b) => a - b)
  return (
    <div className="ml-6 space-y-1">
      <label htmlFor={id} className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">
        {t('geodata.offline.detail')}
      </label>
      <select
        id={id}
        value={value}
        onChange={e => onChange(Number(e.target.value))}
        className={`${areaInputClass} max-w-full`}
      >
        {options.map(zoom => {
          const bytes = sizes?.[zoom]
          return (
            <option key={zoom} value={zoom}>
              {bytes != null && bytes >= 0
                ? t('geodata.offline.detailOption', { zoom, size: fmtKnownBytes(bytes) })
                : t('geodata.offline.detailOptionNoSize', { zoom })}
            </option>
          )
        })}
      </select>
      {sizes && <p className="text-xs text-neutral-600 dark:text-neutral-300">{t('geodata.offline.tileSizes')}</p>}
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.offline.detailHelp')}</p>
    </div>
  )
}

interface FeatureListProps {
  /** Features shown, in canonical order. */
  listed: readonly GeoFeature[]
  selected: readonly GeoFeature[]
  /** Features this server offers; one not offered can be removed but not added. */
  offered: readonly GeoFeature[]
  brouterMode?: GeoBRouterMode
  onToggle: (feature: GeoFeature, checked: boolean) => void
}

/**
 * Checkboxes of the features with their help, the features that require a
 * selected one (it is locked while they are selected) and the note for
 * features this server does not offer.
 */
export function FeatureList({ listed, selected, offered, brouterMode, onToggle }: FeatureListProps) {
  const { t } = useTranslation()
  return (
    <ul className="space-y-1.5">
      {listed.map(f => {
        const dependents = dependentsOf(f, selected, brouterMode)
        const locked = selected.includes(f) && dependents.length > 0
        const notOffered = !offered.includes(f)
        const help = featureHelp(f, brouterMode)
        return (
          <li key={f}>
            <label className="flex items-start gap-2 text-sm text-neutral-800 dark:text-neutral-200">
              <input
                type="checkbox"
                className="mt-1 shrink-0 accent-accent-DEFAULT"
                checked={selected.includes(f)}
                disabled={locked || (notOffered && !selected.includes(f))}
                onChange={e => onToggle(f, e.target.checked)}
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
  )
}

const presetClass =
  'px-2.5 py-1 rounded-md text-xs font-medium border border-neutral-300 dark:border-neutral-700 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed'
const CATEGORY_GROUPS: CategoryGroup[] = ['pois', 'ways', 'areas']

interface FieldsProps {
  options: AreaDialogOptions
  offered: GeoFeature[]
  sizes: Record<number, number> | null
  removesOSM: boolean
}

export function AreaFeatureFields({ options, offered, sizes, removesOSM }: FieldsProps) {
  const { t } = useTranslation()
  const autoId = useId()
  const {
    presets,
    applyPreset,
    listedFeatures,
    features,
    brouterMode,
    toggleFeature,
    hasOffline,
    offlineDetail,
    setOfflineDetail,
    hasOSM,
    autoUpdate,
    setAutoUpdate,
  } = options
  return (
    <>
      <fieldset className="min-w-0 space-y-2">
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
        <FeatureList
          listed={listedFeatures}
          selected={features}
          offered={offered}
          brouterMode={brouterMode}
          onToggle={toggleFeature}
        />
        {hasOffline && <OfflineDetailSelect value={offlineDetail} onChange={setOfflineDetail} sizes={sizes} />}
        {removesOSM && (
          <p role="alert" className="text-xs text-red-700 dark:text-red-400">
            {t('geodata.dialog.removesMapData')}
          </p>
        )}
      </fieldset>

      {hasOSM ? (
        <div className="flex items-center gap-2 text-sm text-neutral-800 dark:text-neutral-200">
          <input
            id={autoId}
            type="checkbox"
            className="shrink-0 accent-accent-DEFAULT"
            checked={autoUpdate}
            onChange={e => setAutoUpdate(e.target.checked)}
          />
          <label htmlFor={autoId}>{t('geodata.dialog.autoUpdate')}</label>
        </div>
      ) : (
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.dialog.autoUpdateNeedsMapData')}</p>
      )}
    </>
  )
}

export function AreaCategoryFields({
  options,
  allCategories,
}: {
  options: AreaDialogOptions
  allCategories: readonly string[]
}) {
  const { t } = useTranslation()
  const allCatsId = useId()
  const { hasOSM, showCategories, explicitCategories, setExplicitCategories, allSelected, toggleCategory, features } =
    options
  const selectedCats = explicitCategories ?? [...allCategories]
  const impacts = explicitCategories ? categoryImpacts(selectedCats, features, allCategories) : []
  if (!hasOSM) return null
  return (
    <div>
      <button
        type="button"
        className="flex items-center gap-1 text-sm font-medium text-neutral-700 dark:text-neutral-300 cursor-pointer"
        aria-expanded={showCategories}
        onClick={options.toggleCategories}
      >
        {showCategories ? <ChevronDown size={14} aria-hidden="true" /> : <ChevronRight size={14} aria-hidden="true" />}
        {t('geodata.dialog.advancedCategories')}
      </button>
      {showCategories && (
        <div className="mt-2 space-y-3 pl-5">
          <div className="flex items-center gap-2 text-sm">
            <input
              id={allCatsId}
              type="checkbox"
              className="shrink-0 accent-accent-DEFAULT"
              checked={explicitCategories === null}
              onChange={e => setExplicitCategories(e.target.checked ? null : [...allCategories])}
            />
            <label htmlFor={allCatsId}>{t('geodata.dialog.allCategories')}</label>
          </div>
          {explicitCategories !== null && (
            <>
              {!allSelected && (
                <p className="text-xs text-neutral-500 dark:text-neutral-400">
                  {t('geodata.categoriesCount', {
                    count: explicitCategories.length,
                    total: allCategories.length,
                  })}
                </p>
              )}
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
                            className="shrink-0 accent-accent-DEFAULT"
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
  )
}
