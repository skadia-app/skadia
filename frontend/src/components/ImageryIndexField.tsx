import { useQuery } from '@tanstack/react-query'
import { memo, useEffect, useId, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import MapSourcePanel, { type FillForm } from '@/components/MapSourcePanel'
import { SearchList } from '@/components/ui/SearchList'
import { Spinner } from '@/components/ui/Spinner'
import { useShownMapArea } from '@/hooks/useShownMapArea'
import {
  entriesInArea,
  IMAGERY_INDEX,
  type ImageryChoice,
  type ImageryEntry,
  ImageryIndexError,
  imageryForm,
  loadImageryIndex,
} from '@/lib/imageryIndex'
import type { MapLayerForm } from '@/lib/mapLayerForm'
import type { MapArea } from '@/lib/mapLayerArea'
import { loadViewport } from '@/lib/mapViewport'

const BUTTON_CLASS =
  'inline-flex shrink-0 items-center gap-1.5 px-3 py-1.5 rounded-lg text-xs font-medium border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 aria-disabled:opacity-50 aria-disabled:cursor-not-allowed transition-colors cursor-pointer'
const LINK_CLASS = 'text-accent-DEFAULT hover:underline'

const HINT_CLASS = 'text-xs text-neutral-500 dark:text-neutral-400'
const WARNING_CLASS = 'text-xs text-amber-700 dark:text-amber-300'

function License({ entry: { license, maybeOnlyForOsm } }: { entry: ImageryEntry }) {
  const { t } = useTranslation()
  return (
    <div className={HINT_CLASS}>
      {license ? (
        <a href={license} target="_blank" rel="noopener noreferrer" className={LINK_CLASS}>
          {t('imageryIndex.license')}
        </a>
      ) : (
        t('imageryIndex.noLicense')
      )}
      {maybeOnlyForOsm && <p className={WARNING_CLASS}>{t('imageryIndex.maybeOnlyForOsm')}</p>}
    </div>
  )
}

function Entry({ entry, onUse }: { entry: ImageryEntry; onUse: () => void }) {
  const { t } = useTranslation()
  const facts = [t(`imageryIndex.categories.${entry.category}`), entry.years].filter(Boolean)
  return (
    <div className="flex items-start justify-between gap-2 px-3 py-2">
      <div className={`min-w-0 break-words ${HINT_CLASS} space-y-0.5`}>
        <p className="text-sm text-neutral-900 dark:text-neutral-100">{entry.name}</p>
        <p>{facts.join(' · ')}</p>
        {/* The index is written in English. */}
        {entry.description && <p lang="en">{entry.description}</p>}
        {entry.credit && <p>{t('imageryIndex.credit', { credit: entry.credit.title })}</p>}
        <License entry={entry} />
      </div>
      <button
        type="button"
        onClick={onUse}
        aria-label={t('imageryIndex.useEntry', { name: entry.name })}
        className={BUTTON_CLASS}
      >
        {t('imageryIndex.use')}
      </button>
    </div>
  )
}

interface ChoiceProps {
  entries: ImageryEntry[]
  area: MapArea
  fill: FillForm
  /** Takes the focus from the button that loaded the index and is gone, but not from another field. */
  takeFocus: boolean
}

/** Chooses between the entries for the shown section and those for the whole world. Drawn again only for new ones. */
const Choice = memo(function Choice({ entries, area, fill, takeFocus }: ChoiceProps) {
  const { t } = useTranslation()
  const name = useId()
  const [coverage, setCoverage] = useState<keyof ImageryChoice>('local')
  const choice = useMemo(() => entriesInArea(entries, area), [entries, area])
  const group = useRef<HTMLFieldSetElement>(null)
  useEffect(() => {
    if (takeFocus && document.activeElement === document.body) group.current?.focus()
  }, [takeFocus])
  return (
    <>
      <fieldset ref={group} tabIndex={-1} className="flex flex-wrap gap-x-4 gap-y-1 focus:outline-none">
        <legend className="mb-1 text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('imageryIndex.coverage')}
        </legend>
        {(['local', 'worldwide'] as const).map(value => (
          <label
            key={value}
            className="flex items-center gap-1.5 text-sm text-neutral-700 dark:text-neutral-300 cursor-pointer"
          >
            <input
              type="radio"
              name={name}
              checked={coverage === value}
              onChange={() => setCoverage(value)}
              className="accent-accent-DEFAULT"
            />
            {t(`imageryIndex.${value}`, { count: choice[value].length })}
          </label>
        ))}
      </fieldset>
      <p className={HINT_CLASS}>
        {t(loadViewport() ? 'imageryIndex.section' : 'imageryIndex.firstSection')} {t('imageryIndex.leftOut')}
      </p>
      <SearchList
        items={choice[coverage]}
        searchText={({ name, description, category, years }) =>
          [name, description, years, t(`imageryIndex.categories.${category}`)].join(' ')
        }
        label={t('imageryIndex.entries')}
        searchLabel={t('imageryIndex.search')}
        itemKey={({ id }) => id}
      >
        {entry => <Entry entry={entry} onUse={() => fill(imageryForm(entry, area), <License entry={entry} />)} />}
      </SearchList>
    </>
  )
})

interface ImageryIndexFieldProps {
  form: MapLayerForm
  onChange: (update: MapLayerForm<'raster_tiles'>) => void
}

/** Searches a public list of aerial images and maps and fills the form of a new layer with an entry. */
export default function ImageryIndexField({ form, onChange }: ImageryIndexFieldProps) {
  const { t } = useTranslation()
  const area = useShownMapArea()
  const [requested, setRequested] = useState(false)
  // Loaded only on request and kept until the page is closed.
  const { data, error, isFetching, refetch } = useQuery({
    queryKey: ['imagery-index'],
    queryFn: ({ signal }) => loadImageryIndex(signal),
    enabled: false,
    retry: false,
    // Without a network it says so at once instead of loading later.
    networkMode: 'always',
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: Number.POSITIVE_INFINITY,
  })
  const loading = isFetching || Boolean(data && !area)

  return (
    <MapSourcePanel title={t('imageryIndex.title')} form={form} onChange={onChange}>
      {fill => (
        <>
          <p className={HINT_CLASS}>
            {t('imageryIndex.hint')}{' '}
            <a href={IMAGERY_INDEX.page} target="_blank" rel="noopener noreferrer" className={LINK_CLASS}>
              Editor Layer Index
            </a>
          </p>
          <p className={WARNING_CLASS}>{t('imageryIndex.terms')}</p>
          {!data && (
            <button
              type="button"
              onClick={() => {
                setRequested(true)
                if (!isFetching) void refetch()
              }}
              aria-disabled={isFetching}
              className={BUTTON_CLASS}
            >
              {isFetching && <Spinner className="h-3.5 w-3.5" />}
              {t('imageryIndex.load', { size: IMAGERY_INDEX.megabytes })}
            </button>
          )}
          <p role="status" className={`empty:mb-0 ${error && !loading ? WARNING_CLASS : HINT_CLASS}`}>
            {loading && t('imageryIndex.loading')}
            {!loading &&
              error &&
              t(`imageryIndex.problems.${error instanceof ImageryIndexError ? error.problem : 'unreachable'}`)}
            {!loading && data && t('imageryIndex.loaded', { count: data.length })}
          </p>
          {data && area && <Choice entries={data} area={area} fill={fill} takeFocus={requested} />}
        </>
      )}
    </MapSourcePanel>
  )
}
