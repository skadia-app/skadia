import { useEffect, useMemo, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchSegmentVersions, isImportedLift, type Segment, type SegmentVersions } from '@/api/segments'
import { localeForLanguage } from '@/i18n/languages'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { segmentPeriodsQuery } from '@/hooks/useSegmentPerformances'
import { formatVersionListPeriod } from '@/lib/segmentVersionPeriod'
import { browserTimeZone } from '@/lib/taskSchedule'
import { invalidateSegmentResults } from '@/lib/valueCheckInvalidation'

function earlierCourses(data: SegmentVersions | undefined) {
  const different = new Set<string>()
  for (const v of data?.versions ?? []) {
    if (
      v.course_differs &&
      !v.is_current &&
      v.id !== data?.reference_version_id &&
      v.valid_until_at &&
      Date.parse(v.valid_until_at) <= Date.now()
    ) {
      different.add(v.id)
    }
  }
  return different
}

export function useSegmentVersionHistory(segment: Segment | undefined, viewerId?: string, admin = false) {
  const { t, i18n } = useTranslation()
  const client = useQueryClient()
  const [selectedId, select] = useState<string | null>(null)
  const trigger = useRef<HTMLButtonElement | null>(null)
  const unsupported = !segment || isImportedLift(segment) || segment.course_kind === 'checkpoint_sequence'
  const isOwner = Boolean(viewerId && viewerId === segment?.created_by)
  const versionsQuery = useQuery({
    ...segmentPeriodsQuery(segment?.id ?? '', viewerId),
    enabled: !unsupported && Boolean(segment.id),
  })
  const canCompare = viewerId && (isOwner || admin) && !unsupported && !versionsQuery.isError
  const data = canCompare ? versionsQuery.data : undefined
  const courses = useMemo(() => earlierCourses(data), [data])
  const requested = selectedId && courses.has(selectedId) ? selectedId : undefined
  const geometry = useQuery({
    queryKey: ['segment-versions', segment?.id, viewerId, 'geometry', data?.state],
    queryFn: () => fetchSegmentVersions(segment!.id, { includeGeometry: true }),
    enabled: Boolean(requested),
    retry: false,
    staleTime: Infinity,
    // Keep the line while it is read again after an edit.
    placeholderData: (previous, query) =>
      query?.queryKey[1] === segment?.id && query?.queryKey[2] === viewerId ? previous : undefined,
  })
  // The segment was changed elsewhere since the list was read.
  const outdated = Boolean(data && geometry.data && !geometry.isPlaceholderData && geometry.data.state !== data.state)
  useEffect(() => {
    if (outdated) invalidateSegmentResults(client)
  }, [outdated, client])
  const selected =
    requested && !geometry.isError
      ? geometry.data?.versions.find(v => v.id === requested && v.course_differs)
      : undefined
  const versions = versionsQuery.data?.versions ?? []
  const allStarts = versions.map(v => v.valid_from_at)
  const periodOpts = { timeZone: browserTimeZone(), locale: localeForLanguage(supportedLanguageFrom(i18n.language)) }
  const overlay = selected?.track_geojson
    ? {
        versionId: selected.id,
        track: selected.track_geojson,
        label: t('segmentDetail.versions.coursePeriod', {
          position: selected.position,
          period: formatVersionListPeriod(
            { from: selected.valid_from_at, until: selected.valid_until_at },
            allStarts,
            t,
            periodOpts,
          ),
        }),
      }
    : undefined
  const toggle = (id: string, button: HTMLButtonElement) => {
    trigger.current = button
    if (id === requested && geometry.isError) {
      void geometry.refetch()
      return
    }
    select(id === selected?.id ? null : id)
  }
  const hide = () => {
    select(null)
    trigger.current?.focus()
  }
  return {
    versionsQuery,
    versions,
    isOwner,
    unsupported,
    allStarts,
    periodOpts,
    overlay,
    hide,
    controls: { courses, selectedId: selected?.id, toggle, loadingId: geometry.isLoading ? requested : undefined },
    geometryError: Boolean(requested && geometry.isError),
    retryGeometry: geometry.refetch,
  }
}

export type SegmentVersionHistory = ReturnType<typeof useSegmentVersionHistory>
