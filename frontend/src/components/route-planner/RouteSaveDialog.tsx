import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { createRoute, setRouteTags, type PlannedRoute, type RouteSegment, type RouteWaypoint } from '@/api/routes'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { useToast } from '@/lib/toast'
import RouteMetadataForm, { type RouteMetadataValues } from './RouteMetadataForm'

type RouteModifiers = Pick<PlannedRoute, 'is_indoor' | 'is_virtual' | 'is_commute'>

interface Props {
  waypoints: RouteWaypoint[]
  segments: RouteSegment[]
  currentProfile: string
  sportType: string
  subType: string | null
  isElectric: boolean
  /** Settings of the planned route that the dialog does not ask for. */
  modifiers: RouteModifiers
  onClose: () => void
  /** Called after a successful save with the saved route */
  onSaved: (route: PlannedRoute) => void
}

export const ROUTE_SAVE_ERROR_MISSING_GEOMETRY = 'route_save_missing_geometry'

export function buildRouteSavePayload({
  metadata,
  modifiers,
  waypoints,
  segments,
}: {
  metadata: RouteMetadataValues
  modifiers: RouteModifiers
  waypoints: RouteWaypoint[]
  segments: RouteSegment[]
}): Partial<PlannedRoute> {
  const combinedCoords = segments.flatMap(seg => seg.geometry?.coordinates ?? [])
  if (combinedCoords.length < 2) {
    throw new Error(ROUTE_SAVE_ERROR_MISSING_GEOMETRY)
  }
  const geometry_geojson = JSON.stringify({
    type: 'LineString',
    coordinates: combinedCoords,
  })

  return {
    name: metadata.name.trim(),
    description: metadata.description.trim() || undefined,
    sport_type: metadata.sport_type,
    sub_type: metadata.sub_type || null,
    is_electric: metadata.is_electric,
    ...modifiers,
    difficulty: metadata.difficulty.trim() || undefined,
    profile: metadata.profile_override,
    waypoints,
    segments,
    geometry_geojson,
  }
}

/** Asks for the details of a new route and saves it. */
export default function RouteSaveDialog({
  waypoints,
  segments,
  currentProfile,
  sportType,
  subType,
  isElectric,
  modifiers,
  onClose,
  onSaved,
}: Props) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()

  const [metadata, setMetadata] = useState<RouteMetadataValues>({
    name: '',
    description: '',
    sport_type: sportType,
    sub_type: subType ?? '',
    is_electric: isElectric,
    difficulty: '',
    tag_ids: [],
    profile_override: currentProfile,
  })

  const { mutate: save, isPending } = useMutation({
    mutationFn: async () => {
      const saved = await createRoute(buildRouteSavePayload({ metadata, modifiers, waypoints, segments }))
      await setRouteTags(saved.id, metadata.tag_ids)
      return saved
    },
    onSuccess: saved => {
      void queryClient.invalidateQueries({ queryKey: ['routes'] })
      void queryClient.invalidateQueries({ queryKey: ['route', saved.id] })
      onSaved(saved)
      onClose()
    },
    onError: err => {
      const message =
        err instanceof Error && err.message === ROUTE_SAVE_ERROR_MISSING_GEOMETRY
          ? t('routePlanner.save.errors.missingGeometry')
          : err instanceof Error
            ? err.message
            : t('auth.errors.unknown_error')
      addToast({
        type: 'error',
        title: t('routePlanner.save.saveFailed'),
        message,
        duration: 0,
      })
    },
  })

  const isValid = metadata.name.trim().length > 0
  const handleClose = isPending ? () => {} : onClose

  return (
    <ModalShell onClose={handleClose} maxWidth="max-w-lg" className="p-0 flex flex-col max-h-[90vh]">
      <div className="flex items-center justify-between px-6 py-4 border-b border-neutral-200 dark:border-neutral-800 flex-shrink-0">
        <h2 className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
          {t('routePlanner.save.title')}
        </h2>
        <button
          type="button"
          onClick={handleClose}
          disabled={isPending}
          className="text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
          aria-label={t('routePlanner.save.close')}
        >
          <X className="w-5 h-5" aria-hidden="true" />
        </button>
      </div>

      <div className="flex-1 overflow-y-auto px-6 py-5">
        <RouteMetadataForm values={metadata} currentProfile={currentProfile} onChange={setMetadata} />
      </div>

      <div className="flex items-center justify-end gap-3 px-6 py-4 border-t border-neutral-200 dark:border-neutral-800 flex-shrink-0">
        <button
          type="button"
          onClick={handleClose}
          disabled={isPending}
          className="px-4 py-2 rounded-lg text-sm font-medium text-neutral-700 dark:text-neutral-300 bg-neutral-100 dark:bg-neutral-800 hover:bg-neutral-200 dark:hover:bg-neutral-700 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
        >
          {t('routePlanner.save.cancel')}
        </button>
        <button
          type="button"
          onClick={() => save()}
          disabled={isPending || !isValid}
          className="flex items-center gap-2 px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
        >
          {isPending && <Spinner className="w-4 h-4" />}
          {isPending ? t('routePlanner.save.saving') : t('routePlanner.save.save')}
        </button>
      </div>
    </ModalShell>
  )
}
