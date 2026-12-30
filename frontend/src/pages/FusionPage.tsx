import { useState, useEffect, useMemo } from 'react'
import { useSearchParams, useNavigate, Link } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchActivityStreams } from '@/api/activities'
import { fetchRecordingGroup, fetchRecordingGroupMembers } from '@/api/recordingGroups'
import { ApiError } from '@/api/client'
import { executeFusionMerge } from '@/api/fusion'
import { fmtDateCompact } from '@/lib/format'
import { type SportOption, sportLabel } from '@/lib/sportTaxonomy'
import { activitySportTuple, sportConflictTupleLabel } from '@/lib/sportConflict'
import { displayActivityTitle } from '@/lib/activityTitle'
import { deviceLabel } from '@/lib/deviceUtils'
import { getSourceColor } from '@/lib/comparisonColors'
import { isSupportedLanguage, type SupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import type { RecordingGroup, RecordingGroupMember, StreamPoint } from '@/api/types'
import { fusableRecordings } from '@/lib/fusableRecordings'
import { SourcesProvider, type SourceInfo } from '@/components/comparison/SourcesContext'
import MultiTrackMap from '@/components/comparison/MultiTrackMap'
import StreamChartContainer from '@/components/comparison/StreamChartContainer'
import { FusionSportSelect } from '@/components/fusion/RecordingGroupSport'
import FusionFieldTable, { FUSION_FIELDS } from '@/components/fusion/FusionFieldTable'
import { useFusionSelection } from '@/components/fusion/useFusionSelection'
import { chooseSources, PRESELECTED_FIELDS, richestSource, sourceCapabilities } from '@/components/fusion/fieldSources'
import { useToast } from '@/lib/toast'
import { invalidateAfterSportAnswer } from '@/lib/sportConflictInvalidation'
import { invalidateAfterFusion } from '@/lib/fusionCacheInvalidation'
import { fusionFailureText, fusionSourcesOutdated, fusionWarningTexts } from '@/lib/fusionMessages'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

// ── Source letter labels ───────────────────────────────────────────────────────

const SOURCE_LETTERS = ['A', 'B', 'C', 'D', 'E', 'F'] as const

function sourceLabel(index: number): string {
  return SOURCE_LETTERS[index] ?? String(index + 1)
}

// ── Activity metadata for the field table ─────────────────────────────────────

export interface FusionActivityInfo {
  id: string
  label: string
  color: string
  deviceLabel?: string | null
  /** Capability flags from the recording and its streams */
  has_gps: boolean
  has_hr: boolean
  has_power: boolean
  has_altitude: boolean
  has_cadence: boolean
  has_temperature: boolean
  has_running_dynamics: boolean
  distance_m: number
}

const storedStreamsKey = (id: string | undefined) => ['activity-streams', id, 'stored']

// ── Group label helper ────────────────────────────────────────────────────────

function groupLabel(group: RecordingGroup | undefined, language: SupportedLanguage): string {
  if (!group) return ''
  // Use primary_activity_id match (single source of truth, consistent with RecordingGroupPage convention).
  // NOT via m.is_primary field.
  const primary = group.members.find(m => m.activity_id === group.primary_activity_id) ?? group.members[0]
  if (!primary) return ''
  const title = displayActivityTitle(primary, '')
  if (title) return title
  return `${sportLabel(primary.sport_type, primary.sub_type, { language })} · ${fmtDateCompact(primary.started_at)}`
}

/** Says which sport the merged recording gets and what that changes in the group. */
function GroupSportNotice({
  needsSport,
  chosen,
}: {
  needsSport: boolean
  chosen?: Parameters<typeof activitySportTuple>[0]
}) {
  const { t, i18n } = useTranslation()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  let text = t('workshopOperations.fusion.primarySport')
  if (needsSport) text = t('workshopOperations.fusion.multisportOnly')
  else if (chosen)
    text = t('workshopOperations.fusion.selectedSport', {
      sport: sportConflictTupleLabel(activitySportTuple(chosen), language),
    })
  return <p className="text-sm text-neutral-700 dark:text-neutral-300">{text}</p>
}

// ── Main component ────────────────────────────────────────────────────────────

export default function FusionPage() {
  const { t } = useTranslation()
  const [params] = useSearchParams()
  const groupId = params.get('group')?.trim()
  if (!groupId) return <FusionHint text={t('workshopOperations.fusion.failures.fusion_group_required')} />
  return <GroupFusion key={groupId} groupId={groupId} />
}

/** Why there is nothing to fuse here, with the way on. */
function FusionHint({
  text,
  groupId,
  onRetry,
  groupGone,
}: {
  text: string
  groupId?: string
  onRetry?: () => void
  /** The group no longer exists, so the way on leads to the activities. */
  groupGone?: boolean
}) {
  const { t } = useTranslation()
  const linkClass = 'text-sm text-accent-DEFAULT hover:underline'
  return (
    <div className="max-w-xl mx-auto px-4 py-12 text-center">
      <h1 className="text-2xl font-bold text-neutral-900 dark:text-neutral-100">
        {t('workshopOperations.fusion.title')}
      </h1>
      <p role="status" className="mt-3 text-neutral-600 dark:text-neutral-400">
        {text}
      </p>
      {onRetry && (
        <button
          type="button"
          onClick={onRetry}
          className="mt-4 cursor-pointer rounded-lg border border-neutral-300 px-4 py-2 text-sm font-medium text-neutral-700 hover:bg-neutral-50 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          {t('common.retry')}
        </button>
      )}
      <div className="mt-4 flex flex-wrap justify-center gap-x-6 gap-y-2">
        {groupId && (
          <Link to={`/activities/group/${groupId}`} className={linkClass}>
            {t('workshopOperations.fusion.backToGroup', { group: '' })}
          </Link>
        )}
        {groupGone && (
          <Link to="/activities" className={linkClass}>
            {t('workshopOperations.recordingGroup.backToActivities')}
          </Link>
        )}
        <Link to="/workshop/fusion" className={linkClass}>
          {t('workshopOperations.fusionQueue.title')}
        </Link>
      </div>
    </div>
  )
}

function GroupFusion({ groupId }: { groupId: string }) {
  const { t } = useTranslation()
  const members = useQuery({
    queryKey: ['recording-group-members', groupId],
    queryFn: () => fetchRecordingGroupMembers(groupId),
  })
  // Set while a merge runs. A refresh in between already reports its sources as
  // used, so the editor keeps what it started with until the merge has ended.
  const [merging, setMerging] = useState<RecordingGroupMember[]>()
  // Kept between renders, so that the editor and its map see the same list.
  const fusable = useMemo(() => fusableRecordings(members.data ?? []), [members.data])
  // Cached members may be from before an activity joined the group, so the
  // sources are chosen only after the refresh.
  if (members.isPending || (members.isFetching && !members.isFetchedAfterMount))
    return (
      <p role="status" className="p-6 text-sm text-neutral-500">
        {t('workshopOperations.fusion.loadingActivities')}
      </p>
    )
  // A group that was dissolved or merged away in the meantime offers nothing any more.
  if (!merging && members.error instanceof ApiError && members.error.status === 404)
    return <FusionHint text={t('workshopOperations.recordingGroup.loadFailed')} groupGone />
  // Any other failed refresh later on keeps the editor and its choices.
  if (!members.data)
    return (
      <FusionHint
        groupId={groupId}
        text={t('workshopOperations.recordingGroup.loadFailed')}
        onRetry={() => void members.refetch()}
      />
    )
  const available = merging ?? fusable
  if (!available.length) return <FusionHint groupId={groupId} text={t('workshopOperations.fusion.tooFewSources')} />
  return (
    <FusionEditor
      groupId={groupId}
      groupMembers={available}
      isMerging={!!merging}
      onMergingChange={running => setMerging(running ? available : undefined)}
    />
  )
}

function FusionEditor({
  groupId,
  groupMembers,
  isMerging,
  onMergingChange,
}: {
  groupId: string
  groupMembers: RecordingGroupMember[]
  isMerging: boolean
  onMergingChange: (running: boolean) => void
}) {
  const { t, i18n } = useTranslation()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  const [searchParams] = useSearchParams()
  const navigate = useNavigate()
  const { addToast } = useToast()
  const { formatDistance } = useUnitFormatters()
  const queryClient = useQueryClient()

  const poolIds = groupMembers.map(m => m.activity_id)
  const sportTypeParam = searchParams.get('sport_type')?.trim().toLowerCase() ?? ''
  const subTypeParam = searchParams.get('sub_type') ?? ''
  const [pickedSport, setPickedSport] = useState<SportOption>()
  const requestedSport =
    sportTypeParam && sportTypeParam !== 'multisport'
      ? {
          sport_type: sportTypeParam,
          sub_type: subTypeParam || undefined,
          is_electric: searchParams.get('is_electric') === 'true',
          is_indoor: searchParams.get('is_indoor') === 'true',
        }
      : undefined

  const {
    selectedSources,
    fieldMap,
    setFieldMap,
    tagsSelection,
    setTagsSelection,
    titleSource,
    setTitleSource,
    gpsPrimarySource,
    setGpsPrimarySource,
    lostFields,
    changeSource,
    removeSource,
    canAddSource,
    addSource,
  } = useFusionSelection(poolIds, (fields, ids) =>
    chooseSources(
      fields,
      ids.map(id =>
        sourceCapabilities(
          id,
          groupMembers.find(m => m.activity_id === id),
          queryClient.getQueryData<StreamPoint[]>(storedStreamsKey(id)),
        ),
      ),
    ),
  )
  const [gpsExtendTrack, setGpsExtendTrack] = useState(false)
  const { data: group } = useQuery({
    queryKey: ['recording-group', groupId],
    queryFn: () => fetchRecordingGroup(groupId),
  })

  // Fetch streams for all selected sources (up to 6 queries)
  const s0Id = selectedSources[0]
  const s1Id = selectedSources[1]
  const s2Id = selectedSources[2]
  const s3Id = selectedSources[3]
  const s4Id = selectedSources[4]
  const s5Id = selectedSources[5]

  const q0 = useQuery({
    queryKey: storedStreamsKey(s0Id),
    queryFn: () => fetchActivityStreams(s0Id!, { values: 'stored' }),
    enabled: !!s0Id,
  })
  const q1 = useQuery({
    queryKey: storedStreamsKey(s1Id),
    queryFn: () => fetchActivityStreams(s1Id!, { values: 'stored' }),
    enabled: !!s1Id,
  })
  const q2 = useQuery({
    queryKey: storedStreamsKey(s2Id),
    queryFn: () => fetchActivityStreams(s2Id!, { values: 'stored' }),
    enabled: !!s2Id,
  })
  const q3 = useQuery({
    queryKey: storedStreamsKey(s3Id),
    queryFn: () => fetchActivityStreams(s3Id!, { values: 'stored' }),
    enabled: !!s3Id,
  })
  const q4 = useQuery({
    queryKey: storedStreamsKey(s4Id),
    queryFn: () => fetchActivityStreams(s4Id!, { values: 'stored' }),
    enabled: !!s4Id,
  })
  const q5 = useQuery({
    queryKey: storedStreamsKey(s5Id),
    queryFn: () => fetchActivityStreams(s5Id!, { values: 'stored' }),
    enabled: !!s5Id,
  })

  const streamQueries = [q0, q1, q2, q3, q4, q5]

  // A merged activity has no legs. When every recording is a container
  // there is no standalone sport to inherit from the sources.
  const needsSport =
    !requestedSport &&
    selectedSources.length >= 2 &&
    selectedSources.every(id => groupMembers.find(m => m.activity_id === id)?.sport_type === 'multisport')
  const choice = needsSport && pickedSport
  const sportSelection = choice ? { sport_type: choice.value, sub_type: choice.subType } : requestedSport

  // ── Build SourceInfo + FusionActivityInfo in a single pass ───────────────────

  const { sources, fusionActivities } = useMemo(() => {
    const srcs: SourceInfo[] = []
    const fusions: FusionActivityInfo[] = []

    for (let i = 0; i < selectedSources.length; i++) {
      const id = selectedSources[i]
      const member = groupMembers.find(m => m.activity_id === id)
      const streams = streamQueries[i]?.data
      const dl = deviceLabel(
        member?.recording_device_name ?? member?.source_device,
        member?.source,
        member?.original_file_format,
      )

      srcs.push({
        id,
        label: `${sourceLabel(i)}${dl ? ` · ${dl}` : ''}`,
        color: getSourceColor(i),
        streams,
      })

      fusions.push({
        ...sourceCapabilities(id, member, streams),
        label: sourceLabel(i),
        color: getSourceColor(i),
        deviceLabel: dl,
        distance_m: member?.distance_m ?? 0,
      })
    }

    return { sources: srcs, fusionActivities: fusions }
    // eslint-disable-next-line react-hooks/exhaustive-deps
    // Intentional: streamQueries is an inline array rebuilt every render —
    // including them would invalidate the memo on every render. The individual .data
    // refs below are the correct semantic deps; ESLint can't see through the array
    // index access and incorrectly flags the intermediary arrays as missing.
  }, [selectedSources, groupMembers, q0.data, q1.data, q2.data, q3.data, q4.data, q5.data])

  // ── Auto-select fields based on richest source ────────────────────────────────

  // Until all data has arrived the richest source is unknown and only GPS, which
  // the group already reports, could be chosen. A failed request does not block.
  const dataLoading = streamQueries.some(query => query.isLoading)
  useEffect(() => {
    const richest = richestSource(fusionActivities)
    if (dataLoading || !richest) return
    if (!lostFields.length && Object.keys(fieldMap).length > 0) return
    const fields = lostFields.length ? lostFields.filter(field => !fieldMap[field]) : PRESELECTED_FIELDS
    const chosen = chooseSources(fields, lostFields.length ? fusionActivities : [richest])
    if (Object.keys(chosen).length) setFieldMap(previous => ({ ...chosen, ...previous }))
  }, [dataLoading, fusionActivities, fieldMap, lostFields, setFieldMap])

  // ── Pool item labels ──────────────────────────────────────────────────────────

  function poolItemLabel(id: string): string {
    const member = groupMembers.find(m => m.activity_id === id)
    if (member) {
      const dl =
        deviceLabel(member.recording_device_name ?? member.source_device, member.source, member.original_file_format) ??
        ''
      const dist = member.distance_m != null ? formatDistance(member.distance_m) : '—'
      const date = fmtDateCompact(member.started_at, null)
      return [displayActivityTitle(member, t('workshopOperations.common.untitled')), date, dist, dl]
        .filter(Boolean)
        .join(' — ')
    }
    return id.slice(0, 8) + '…'
  }

  // ── Fusion execution ──────────────────────────────────────────────────────────

  const handleExecute = async () => {
    if (!canExecute) return
    onMergingChange(true)
    try {
      const result = await executeFusionMerge({
        sources: selectedSources,
        field_map: fieldMap,
        gps_fusion_config:
          fieldMap[FUSION_FIELDS.GPS] === 'fuse'
            ? { primary_source: gpsPrimarySource || selectedSources[0], extend_track: gpsExtendTrack }
            : undefined,
        ...(sportSelection && { sport: sportSelection }),
        title_source: titleSource ?? undefined,
        tags_merge: tagsSelection === 'fuse',
        tags_source: tagsSelection && tagsSelection !== 'fuse' ? tagsSelection : undefined,
        fit_level: false,
        group_id: groupId,
      })

      invalidateAfterFusion(queryClient, {
        recordingGroupId: groupId,
        activityIds: [...selectedSources, result.id],
      })

      if (sportSelection) invalidateAfterSportAnswer(queryClient)

      // Surface non-fatal backend warnings (gear copy failed, title nil, etc.)
      // defensively — absent field means no warnings (backward-compatible with
      // older server versions that don't send the field).
      // Aggregate into a single toast to avoid stacking multiple duration:0 blockers
      // when the backend emits several warnings at once (R2-8).
      const warnings = fusionWarningTexts(result, t)
      if (warnings.length > 0) {
        const warningMessage = warnings.join(' · ')
        // Long warning lists switch to sticky-mode (duration:0) per
        // frontend/CLAUDE.md — user must dismiss explicitly to ensure they've
        // read the context. Threshold: ≥3 warnings or >200 chars. Below the
        // threshold the linear formula is bounded to 8–15 s so short messages
        // don't linger unnecessarily. (R4-9)
        const isLongOrMany = warnings.length >= 3 || warningMessage.length > 200
        const warningDuration = isLongOrMany ? 0 : Math.max(8000, Math.min(15000, warningMessage.length * 80))
        addToast({
          type: 'warning',
          title: t('workshopOperations.fusion.toasts.warningTitle', { count: warnings.length }),
          message: warningMessage,
          duration: warningDuration,
        })
      }

      // A fusion into a group always makes the result the group's primary
      // recording (the server stores it as the user's choice).
      addToast({
        type: 'success',
        title: t('workshopOperations.fusion.toasts.completedTitle'),
        message: t('workshopOperations.fusion.toasts.primarySetMessage'),
      })
      // The editor stays locked until the activity page has replaced it.
      navigate(`/activities/${result.id}`)
    } catch (err) {
      console.error('Fusion failed:', err)
      if (fusionSourcesOutdated(err))
        void queryClient.invalidateQueries({ queryKey: ['recording-group-members', groupId] })
      addToast({
        type: 'error',
        title: t('workshopOperations.fusion.toasts.failedTitle'),
        message: fusionFailureText(err, t),
        duration: 0,
      })
      onMergingChange(false)
    }
  }

  const waitingForReplacement = dataLoading && lostFields.some(field => !fieldMap[field])
  const canExecute =
    selectedSources.length >= 2 &&
    Object.keys(fieldMap).length > 0 &&
    !waitingForReplacement &&
    !isMerging &&
    (!needsSport || !!sportSelection)

  return (
    <div className="max-w-7xl mx-auto px-4 py-6 space-y-6">
      {/* Header */}
      <div className="flex items-start justify-between gap-4 flex-wrap">
        <div>
          <div className="flex items-center gap-2 mb-1">
            <Link
              to={`/activities/group/${groupId}`}
              className="text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
            >
              {t('workshopOperations.fusion.backToGroup', {
                group: group && groupLabel(group, language) ? ` "${groupLabel(group, language)}"` : '',
              })}
            </Link>
          </div>
          <h1 className="text-2xl font-bold text-neutral-900 dark:text-neutral-100">
            {t('workshopOperations.fusion.title')}
          </h1>
          <p className="text-sm text-neutral-500 mt-1">{t('workshopOperations.fusion.description')}</p>
          <p className="text-xs text-neutral-400 mt-0.5">{t('workshopOperations.fusion.keepOriginals')}</p>
        </div>
      </div>

      {/* Source selection */}
      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-5">
        <h2 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300 mb-3">
          {t('workshopOperations.fusion.sourceActivities')}
        </h2>

        <div className="space-y-0">
          {selectedSources.map((id, index) => (
            <div
              key={`${id}-${index}`}
              className="flex items-center gap-3 py-2 border-b border-neutral-100 dark:border-neutral-800"
            >
              {/* Color dot */}
              <span
                className="inline-block w-3 h-3 rounded-full flex-shrink-0"
                style={{ backgroundColor: getSourceColor(index) }}
              />
              {/* Letter label */}
              <span className="text-sm font-medium w-6 text-neutral-700 dark:text-neutral-300 flex-shrink-0">
                {sourceLabel(index)}
              </span>
              {/* Dropdown */}
              <select
                value={id}
                onChange={e => changeSource(index, e.target.value)}
                className="min-w-0 flex-1 text-sm border border-neutral-200 dark:border-neutral-700 rounded-lg px-3 py-1.5 bg-white dark:bg-neutral-800 text-neutral-800 dark:text-neutral-200 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT/40"
              >
                {poolIds
                  .filter(pid => pid === id || !selectedSources.includes(pid))
                  .map(pid => (
                    <option key={pid} value={pid}>
                      {poolItemLabel(pid)}
                    </option>
                  ))}
              </select>
              {/* Remove button — keep min 2 sources */}
              <button
                onClick={() => removeSource(index)}
                disabled={selectedSources.length <= 2}
                title={t('workshopOperations.fusion.removeSourceTitle')}
                className="text-neutral-400 hover:text-red-500 p-1 cursor-pointer disabled:opacity-30 disabled:cursor-not-allowed transition-colors flex-shrink-0"
              >
                <svg className="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M6 18L18 6M6 6l12 12" />
                </svg>
              </button>
            </div>
          ))}

          {/* Add source button */}
          {canAddSource && (
            <button
              onClick={addSource}
              className="flex items-center gap-2 text-sm text-accent-DEFAULT hover:text-accent-600 py-2 mt-1 cursor-pointer transition-colors"
            >
              <svg className="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 4v16m8-8H4" />
              </svg>
              {t('workshopOperations.fusion.addSource')}
              <span className="text-xs text-neutral-400">{t('workshopOperations.fusion.maxSources')}</span>
            </button>
          )}
          {selectedSources.length < 2 && (
            <p role="status" className="py-2 text-sm text-neutral-600 dark:text-neutral-400">
              {t('workshopOperations.fusion.selectTwoSources')}
            </p>
          )}
        </div>
      </div>

      {selectedSources.length >= 2 && <GroupSportNotice needsSport={needsSport} chosen={requestedSport} />}
      {needsSport && <FusionSportSelect sport={pickedSport} onChange={setPickedSport} />}

      {/* Map + Chart — only when 2+ sources selected */}
      {selectedSources.length >= 2 && (
        <SourcesProvider sources={sources}>
          <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
            <MultiTrackMap height="16rem" />
            <StreamChartContainer chartHeight={140} />
          </div>
        </SourcesProvider>
      )}

      {/* Field table, including title/tag metadata rows */}
      {selectedSources.length >= 2 && (
        <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-5">
          <h2 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300 mb-3">
            {t('workshopOperations.fusion.chooseFieldSources')}
          </h2>
          <FusionFieldTable
            activities={fusionActivities}
            fieldMap={fieldMap}
            onFieldChange={(field, sourceId) => setFieldMap(prev => ({ ...prev, [field]: sourceId }))}
            titleSource={titleSource}
            onTitleChange={setTitleSource}
            tagsSelection={tagsSelection}
            onTagsChange={setTagsSelection}
          />

          {/* GPS Fusion configuration */}
          {fieldMap[FUSION_FIELDS.GPS] === 'fuse' && (
            <div className="mt-4 p-3 bg-neutral-50 dark:bg-neutral-800 rounded-lg space-y-2">
              <p className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
                {t('workshopOperations.fusion.gpsConfig')}
              </p>
              <div className="flex flex-wrap items-center gap-4">
                <label className="flex items-center gap-2 text-xs text-neutral-600 dark:text-neutral-400">
                  <span>{t('workshopOperations.fusion.primaryGpsSource')}</span>
                  <select
                    value={gpsPrimarySource || selectedSources[0]}
                    onChange={e => setGpsPrimarySource(e.target.value)}
                    className="text-xs rounded border border-neutral-300 dark:border-neutral-600 px-2 py-1 bg-white dark:bg-neutral-700 focus:outline-none"
                  >
                    {selectedSources.map((id, i) => (
                      <option key={id} value={id}>
                        {sourceLabel(i)}
                      </option>
                    ))}
                  </select>
                </label>
                <label className="flex items-center gap-1.5 text-xs text-neutral-600 dark:text-neutral-400 cursor-pointer">
                  <input
                    type="checkbox"
                    checked={gpsExtendTrack}
                    onChange={e => setGpsExtendTrack(e.target.checked)}
                    className="accent-accent-DEFAULT"
                  />
                  {t('workshopOperations.fusion.extendTrack')}
                </label>
              </div>
            </div>
          )}
        </div>
      )}

      {/* Execute-Button */}
      {selectedSources.length >= 2 && (
        <div className="flex flex-wrap items-center justify-between gap-4">
          <p className="text-xs text-neutral-400">
            {Object.keys(fieldMap).length === 0
              ? t('workshopOperations.fusion.selectFieldHint')
              : t('workshopOperations.fusion.configuredFields', { count: Object.keys(fieldMap).length })}
          </p>
          <div className="flex flex-wrap items-center gap-3">
            <Link
              to={`/activities/group/${groupId}`}
              className="px-4 py-2.5 border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 rounded-lg text-sm font-medium hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors"
            >
              {t('common.cancel')}
            </Link>
            <button
              onClick={handleExecute}
              disabled={!canExecute}
              className="cursor-pointer px-6 py-2.5 bg-accent-DEFAULT text-white rounded-lg font-medium text-sm hover:bg-accent-600 disabled:opacity-40 disabled:cursor-not-allowed transition-colors"
            >
              {isMerging ? t('workshopOperations.fusion.merging') : t('workshopOperations.fusion.merge')}
            </button>
          </div>
        </div>
      )}
    </div>
  )
}
