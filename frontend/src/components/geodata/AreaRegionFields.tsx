import { useId } from 'react'
import type { Dispatch, SetStateAction } from 'react'
import { useTranslation } from 'react-i18next'
import type { GeoArea, GeoBBox, GeoCatalogEntry } from '@/api/geodata'
import { formatList } from '@/lib/format'
import type { AreaDialogProps, AddTab, PrefillOrigin } from './AreaDialog'
import BBoxPicker, { sameBBox } from './BBoxPicker'
import CatalogRegionList from './CatalogRegionList'
import RegionTabList, { regionPanelId, regionTabId } from './RegionTabList'
import { regionName } from './geodataLabels'
import { areaInputClass as inputClass } from './AreaFeatureFields'

const clampedMessage: Record<PrefillOrigin, string> = {
  data: 'geodata.dialog.prefillClamped',
  activities: 'geodata.dialog.prefillClampedActivities',
  link: 'geodata.dialog.prefillClampedLink',
  request: 'geodata.dialog.prefillClampedRequest',
}

interface Props extends Pick<AreaDialogProps, 'request' | 'initialBBoxClamped' | 'initialBBoxOrigin' | 'initialBBox'> {
  tab: AddTab
  setTab: (tab: AddTab) => void
  regionIds: string[]
  setRegionIds: Dispatch<SetStateAction<string[]>>
  bbox: GeoBBox | null
  setBBox: (bbox: GeoBBox | null) => void
  rectLabel: string
  setRectLabel: (value: string) => void
  catalog: GeoCatalogEntry[] | undefined
  catalogLoading: boolean
  areas: GeoArea[]
  maxSqDeg: number
  regionLabel: (id: string) => string
  areaLabel: (id: string) => string
}

export function AreaRegionFields(props: Props) {
  const { t } = useTranslation()
  const tabsId = useId()
  const nameId = useId()
  const nameHintId = useId()
  const selectedRegions = props.regionIds
    .map(id => props.catalog?.find(entry => entry.id === id))
    .filter((entry): entry is GeoCatalogEntry => entry !== undefined)
  return (
    <div className="space-y-3">
      {!props.request && <RegionTabList tab={props.tab} tabsId={tabsId} onChange={props.setTab} />}
      {props.tab === 'catalog' && props.request ? (
        // The request names the region: it is not chosen again.
        <p className="text-sm text-neutral-800 dark:text-neutral-200">
          {t('geodata.dialog.requestedRegion', { label: formatList(props.regionIds.map(props.regionLabel)) })}
        </p>
      ) : props.tab === 'catalog' ? (
        <fieldset
          id={regionPanelId(tabsId, 'catalog')}
          role="tabpanel"
          aria-labelledby={regionTabId(tabsId, 'catalog')}
          className="min-w-0 space-y-2"
        >
          <legend className="sr-only">{t('geodata.dialog.region')}</legend>
          <CatalogRegionList
            catalog={props.catalog}
            loading={props.catalogLoading}
            selected={props.regionIds}
            onChange={props.setRegionIds}
          />
          {selectedRegions.length > 0 && (
            <p className="text-xs text-neutral-600 dark:text-neutral-400">
              {t('geodata.dialog.selected', {
                label: formatList(selectedRegions.map(r => regionName(r))),
              })}
            </p>
          )}
        </fieldset>
      ) : (
        <div
          id={regionPanelId(tabsId, 'bbox')}
          role={props.request ? undefined : 'tabpanel'}
          aria-labelledby={props.request ? undefined : regionTabId(tabsId, 'bbox')}
          className="space-y-3"
        >
          {props.initialBBoxClamped && sameBBox(props.bbox, props.initialBBox) && (
            <p role="note" className="text-xs text-amber-700 dark:text-amber-400">
              {t(clampedMessage[props.initialBBoxOrigin ?? 'data'])}
            </p>
          )}
          <BBoxPicker
            value={props.bbox}
            onChange={props.setBBox}
            areas={props.areas.map(a => ({ id: a.id, label: props.areaLabel(a.id), bbox: a.bbox }))}
            maxSqDeg={props.maxSqDeg}
          />
          <div className="space-y-1">
            <label htmlFor={nameId} className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">
              {t('geodata.dialog.rectName')}
            </label>
            <input
              id={nameId}
              type="text"
              value={props.rectLabel}
              onChange={e => props.setRectLabel(e.target.value)}
              aria-describedby={nameHintId}
              placeholder={t('geodata.dialog.rectNamePlaceholder')}
              className={`${inputClass} w-full`}
            />
            <p id={nameHintId} className="text-xs text-neutral-500 dark:text-neutral-400">
              {t('geodata.dialog.rectNameHint')}
            </p>
          </div>
          <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.dialog.rectOverlapNote')}</p>
        </div>
      )}
    </div>
  )
}
