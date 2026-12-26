import { useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getMe } from '@/api/auth'
import { useZoneConfirmation } from '@/hooks/useZoneConfirmation'
import { useToast } from '@/lib/toast'
import {
  createTargetPlace,
  createTargetRegion,
  deleteTargetPlace,
  deleteTargetRegion,
  listTargetPlaces,
  listTargetRegions,
  type TargetPlaceKind,
  type TargetRegionKind,
} from '@/api/targetObjects'
import PlaceRegionEditor, { type PlaceRegionEditorValue } from '@/components/target-objects/PlaceRegionEditor'
import { placeKindLabel, regionKindLabel, targetVisibilityLabel } from '@/components/target-objects/targetLabels'
import {
  asPointGeometry,
  asRegionGeometry,
  targetObjectErrorMessage,
  targetObjectRights,
} from '@/components/target-objects/targetObjectForm'

export default function TargetObjectsPage() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const askAboutZone = useZoneConfirmation()
  const [mode, setMode] = useState<'place' | 'region'>('place')
  const [search, setSearch] = useState('')
  const [searchParams, setSearchParams] = useSearchParams()
  const ownPrivate = searchParams.get('own_private') === 'true'
  const filters = {
    search,
    limit: 100,
    ...(ownPrivate && { owner: 'me' as const, visibility_mode: 'private' as const }),
  }
  const { data: me } = useQuery({ queryKey: ['me'], queryFn: getMe, staleTime: 60_000 })
  const places = useQuery({
    queryKey: ['target-places', filters],
    queryFn: () => listTargetPlaces(filters),
  })
  const regions = useQuery({
    queryKey: ['target-regions', filters],
    queryFn: () => listTargetRegions(filters),
  })

  const createMutation = useMutation<unknown, Error, { value: PlaceRegionEditorValue; confirmed?: boolean }>({
    mutationFn: ({ value, confirmed }) => {
      const common = {
        name: value.name,
        visibility: value.visibility,
        access_scope_id: value.access_scope_id,
        origin_key: 'manual',
        privacy_zone_confirmed: confirmed,
      }
      return value.mode === 'place'
        ? createTargetPlace({
            ...common,
            place_kind: value.kind as TargetPlaceKind,
            geometry: asPointGeometry(value.geometry),
          })
        : createTargetRegion({
            ...common,
            region_kind: value.kind as TargetRegionKind,
            geometry: asRegionGeometry(value.geometry),
          })
    },
    onSuccess: (_, { value }) => {
      queryClient.invalidateQueries({ queryKey: [value.mode === 'place' ? 'target-places' : 'target-regions'] })
      addToast({
        type: 'success',
        title: value.mode === 'place' ? t('targetObjects.placeSaved') : t('targetObjects.regionSaved'),
      })
    },
    onError: (error, { value }) => {
      if (askAboutZone(error, () => createMutation.mutate({ value, confirmed: true }), value.mode)) return
      addToast({
        type: 'error',
        title: value.mode === 'place' ? t('targetObjects.placeSaveFailed') : t('targetObjects.regionSaveFailed'),
        message: targetObjectErrorMessage(error, t),
        duration: 0,
      })
    },
  })
  const archivePlaceMutation = useMutation({
    mutationFn: deleteTargetPlace,
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['target-places'] })
      addToast({ type: 'success', title: t('targetObjects.placeArchived') })
    },
    onError: error =>
      addToast({
        type: 'error',
        title: t('targetObjects.placeArchiveFailed'),
        message: targetObjectErrorMessage(error, t),
        duration: 0,
      }),
  })
  const archiveRegionMutation = useMutation({
    mutationFn: deleteTargetRegion,
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['target-regions'] })
      addToast({ type: 'success', title: t('targetObjects.regionArchived') })
    },
    onError: error =>
      addToast({
        type: 'error',
        title: t('targetObjects.regionArchiveFailed'),
        message: targetObjectErrorMessage(error, t),
        duration: 0,
      }),
  })

  return (
    <div className="space-y-6">
      <div className="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
        <div>
          <h1 className="text-2xl font-semibold tracking-normal">{t('targetObjects.title')}</h1>
          <p className="mt-1 text-sm text-neutral-500 dark:text-neutral-400">{t('targetObjects.description')}</p>
        </div>
        <div className="space-y-2 sm:w-72">
          <input
            value={search}
            onChange={event => setSearch(event.target.value)}
            placeholder={t('targetObjects.search')}
            className="w-full rounded-md border border-neutral-300 bg-white px-3 py-2 text-sm dark:border-neutral-700 dark:bg-neutral-900"
          />
          <label className="flex cursor-pointer items-center gap-2 text-sm text-neutral-600 dark:text-neutral-400">
            <input
              type="checkbox"
              checked={ownPrivate}
              onChange={event =>
                setSearchParams(event.target.checked ? { own_private: 'true' } : {}, { replace: true })
              }
              className="h-4 w-4 rounded accent-accent-DEFAULT"
            />
            {t('targetObjects.ownPrivate')}
          </label>
        </div>
      </div>

      <div className="flex gap-2">
        <button className={tabClass(mode === 'place')} onClick={() => setMode('place')}>
          {t('targetObjects.place')}
        </button>
        <button className={tabClass(mode === 'region')} onClick={() => setMode('region')}>
          {t('targetObjects.region')}
        </button>
      </div>

      <PlaceRegionEditor
        key={mode}
        mode={mode}
        busy={createMutation.isPending}
        onSubmit={value => createMutation.mutate({ value })}
      />

      <section className="grid gap-4 lg:grid-cols-2">
        <ObjectList title={t('targetObjects.places')} loading={places.isLoading}>
          {(places.data?.places ?? []).map(place => (
            <ObjectRow
              key={place.id}
              href={`/objects/place/${place.id}`}
              name={place.name}
              kind={placeKindLabel(place.place_kind, t)}
              visibility={targetVisibilityLabel(place.visibility, t)}
              canArchive={targetObjectRights(place, me).canArchive}
              archiveBusy={archivePlaceMutation.isPending}
              onArchive={() => archivePlaceMutation.mutate(place.id)}
            />
          ))}
        </ObjectList>
        <ObjectList title={t('targetObjects.regions')} loading={regions.isLoading}>
          {(regions.data?.regions ?? []).map(region => (
            <ObjectRow
              key={region.id}
              href={`/objects/region/${region.id}`}
              name={region.name}
              kind={regionKindLabel(region.region_kind, t)}
              visibility={targetVisibilityLabel(region.visibility, t)}
              canArchive={targetObjectRights(region, me).canArchive}
              archiveBusy={archiveRegionMutation.isPending}
              onArchive={() => archiveRegionMutation.mutate(region.id)}
            />
          ))}
        </ObjectList>
      </section>
    </div>
  )
}

function ObjectList({ title, loading, children }: { title: string; loading: boolean; children: React.ReactNode }) {
  const { t } = useTranslation()
  return (
    <section className="space-y-3">
      <h2 className="text-lg font-semibold">{title}</h2>
      {loading ? (
        <p className="text-sm text-neutral-500">{t('targetObjects.loading')}</p>
      ) : (
        <div className="divide-y divide-neutral-200 rounded-lg border border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
          {children}
        </div>
      )}
    </section>
  )
}

function ObjectRow({
  href,
  name,
  kind,
  visibility,
  canArchive,
  archiveBusy,
  onArchive,
}: {
  href: string
  name: string
  kind: string
  visibility: string
  canArchive: boolean
  archiveBusy: boolean
  onArchive: () => void
}) {
  const { t } = useTranslation()
  return (
    <div className="flex items-center justify-between gap-3 p-3">
      <Link to={href} className="min-w-0 hover:text-neutral-900 dark:hover:text-neutral-100">
        <p className="truncate text-sm font-medium">{name}</p>
        <p className="text-xs text-neutral-500 dark:text-neutral-400">
          {kind} · {visibility}
        </p>
      </Link>
      {canArchive && (
        <button
          onClick={onArchive}
          disabled={archiveBusy}
          className="rounded-md border border-neutral-300 px-3 py-1.5 text-sm disabled:cursor-not-allowed disabled:opacity-50 dark:border-neutral-700"
        >
          {archiveBusy ? t('targetObjects.archiving') : t('targetObjects.archive')}
        </button>
      )}
    </div>
  )
}

function tabClass(active: boolean) {
  return active
    ? 'rounded-md bg-neutral-900 px-3 py-2 text-sm font-medium text-white dark:bg-neutral-100 dark:text-neutral-900'
    : 'rounded-md border border-neutral-300 px-3 py-2 text-sm font-medium dark:border-neutral-700'
}
