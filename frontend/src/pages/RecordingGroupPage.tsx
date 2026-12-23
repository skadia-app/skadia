// RecordingGroupPage — View and manage a single recording group.
// Shows member cards, multi-track map, stream chart comparison, and summary table.

import { useState, useMemo, useEffect, useCallback } from 'react'
import { createPortal } from 'react-dom'
import { useParams, useNavigate, Link } from 'react-router-dom'
import { useQuery, useQueries, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  fetchRecordingGroup,
  setGroupPrimary,
  setGroupPrimaryAuto,
  setGroupSportType,
  dissolveRecordingGroup,
  type RecordingGroupSportPayload,
} from '@/api/recordingGroups'
import { fetchActivity, fetchActivityStreams } from '@/api/activities'
import type { RecordingGroup, RecordingGroupPrimaryChoice } from '@/api/types'
import { invalidateAfterFusion } from '@/lib/fusionCacheInvalidation'
import { recordingGroupErrorText } from '@/lib/recordingGroupError'
import { SourcesProvider, type SourceInfo } from '@/components/comparison/SourcesContext'
import MultiTrackMap from '@/components/comparison/MultiTrackMap'
import StreamChartContainer from '@/components/comparison/StreamChartContainer'
import ComparisonSummaryTable from '@/components/comparison/ComparisonSummaryTable'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { getSourceColor } from '@/lib/comparisonColors'
import { sportDetailLabel } from '@/lib/sportTaxonomy'
import { formatDuration } from '@/lib/utils'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useToast } from '@/lib/toast'
import SportConflictBanner, { type SportConflictChoice } from '@/components/fusion/SportConflictBanner'
import { isSupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'

// ── Helpers ───────────────────────────────────────────────────────────────────

function formatDate(iso: string, locale: string): string {
  const d = new Date(iso)
  return d.toLocaleDateString(locale, { day: 'numeric', month: 'short', year: 'numeric' })
}

function formatFileFormat(fmt: string | null | undefined): string {
  if (!fmt) return '—'
  return fmt.toUpperCase()
}

// ── Source Card ───────────────────────────────────────────────────────────────

interface PrimaryChoiceLineProps {
  choice: RecordingGroupPrimaryChoice
  /** The primary recording is the result of a fusion of members. */
  isFused: boolean
  onChooseAutomatically: () => void
  disabled: boolean
}

function PrimaryChoiceLine({ choice, isFused, onChooseAutomatically, disabled }: PrimaryChoiceLineProps) {
  const { t } = useTranslation()
  const choiceLabels: Record<RecordingGroupPrimaryChoice, string> = {
    auto: t('workshopOperations.recordingGroup.primaryChoice.auto'),
    // A fusion stores its result like a choice of the user.
    user: isFused
      ? t('workshopOperations.recordingGroup.primaryChoice.fused')
      : t('workshopOperations.recordingGroup.primaryChoice.user'),
    legacy: t('workshopOperations.recordingGroup.primaryChoice.legacy'),
  }

  return (
    <div className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
      <p className="flex flex-wrap items-center gap-x-2">
        <span>{choiceLabels[choice]}</span>
        {choice !== 'auto' && (
          <button
            type="button"
            onClick={onChooseAutomatically}
            disabled={disabled}
            className="text-accent-DEFAULT hover:underline cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {t('workshopOperations.recordingGroup.chooseAutomatically')}
          </button>
        )}
      </p>
      {choice !== 'auto' && <p className="mt-0.5">{t('workshopOperations.recordingGroup.chooseAutomaticallyHint')}</p>}
    </div>
  )
}

interface SourceCardProps {
  activityId: string
  color: string
  /** How the primary recording was chosen; null for the other recordings. */
  primaryChoice: RecordingGroupPrimaryChoice | null
  isFused: boolean
  deviceName: string
  fileFormat: string | null
  fieldCount: number
  distanceM: number | null | undefined
  durationS: number | null | undefined
  sportType: string
  subType?: string | null
  isElectric?: boolean
  isIndoor?: boolean
  isVirtual?: boolean
  onSetPrimary: () => void
  onChooseAutomatically: () => void
  isSettingPrimary: boolean
}

function SourceCard({
  activityId,
  color,
  primaryChoice,
  isFused,
  deviceName,
  fileFormat,
  fieldCount,
  distanceM,
  durationS,
  sportType,
  subType,
  isElectric,
  isIndoor,
  isVirtual,
  onSetPrimary,
  onChooseAutomatically,
  isSettingPrimary,
}: SourceCardProps) {
  const { t, i18n } = useTranslation()
  const { formatDistance } = useUnitFormatters()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  const isPrimary = primaryChoice !== null
  const parts: string[] = []
  if (fileFormat) parts.push(formatFileFormat(fileFormat))
  if (fieldCount > 0) parts.push(t('workshopOperations.recordingGroup.fieldCount', { count: fieldCount }))
  if (distanceM != null && distanceM > 0) parts.push(formatDistance(distanceM))
  if (durationS != null && durationS > 0) parts.push(formatDuration(durationS))

  return (
    <div
      className={[
        'bg-white dark:bg-neutral-900 rounded-xl p-4 transition-all duration-150 cursor-pointer',
        'hover:shadow-md hover:-translate-y-px',
        isPrimary ? 'border-2 border-accent-DEFAULT' : 'border border-neutral-200 dark:border-neutral-800',
      ].join(' ')}
    >
      {/* Header row: dot + name + primary badge/button */}
      <div className="flex items-center gap-2 mb-2">
        <span className="w-2.5 h-2.5 rounded-full flex-shrink-0" style={{ backgroundColor: color }} />
        <Link
          to={`/activities/${activityId}`}
          className="font-semibold text-sm text-neutral-800 dark:text-neutral-100 truncate hover:underline flex-1 min-w-0"
          onClick={e => e.stopPropagation()}
        >
          {deviceName}
        </Link>
        {isPrimary ? (
          <span className="ml-auto flex-shrink-0 text-xs bg-accent-DEFAULT/10 text-accent-DEFAULT px-2 py-0.5 rounded-full font-semibold">
            {t('workshopOperations.recordingGroup.primaryBadge')}
          </span>
        ) : (
          <button
            className="ml-auto flex-shrink-0 text-xs text-neutral-400 hover:text-accent-DEFAULT border border-neutral-200 hover:border-accent-DEFAULT dark:border-neutral-700 dark:hover:border-accent-DEFAULT rounded px-2 py-0.5 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            onClick={e => {
              e.preventDefault()
              onSetPrimary()
            }}
            disabled={isSettingPrimary}
          >
            {t('workshopOperations.recordingGroup.setPrimary')}
          </button>
        )}
      </div>

      {/* Details */}
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{parts.join(' · ')}</p>
      <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-1">
        {t('workshopOperations.recordingGroup.sportLabel')}{' '}
        <span className="text-neutral-600 dark:text-neutral-300">
          {sportDetailLabel(sportType, subType, language)}
          {(isElectric || isIndoor || isVirtual) && (
            <span className="ml-1 text-[10px] uppercase">{isElectric ? 'E' : isIndoor ? 'I' : 'V'}</span>
          )}
        </span>
      </p>
      {primaryChoice && (
        <PrimaryChoiceLine
          choice={primaryChoice}
          isFused={isFused}
          onChooseAutomatically={onChooseAutomatically}
          disabled={isSettingPrimary}
        />
      )}
    </div>
  )
}

// ── Page ──────────────────────────────────────────────────────────────────────

export default function RecordingGroupPage() {
  const { t, i18n } = useTranslation()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  const { groupId } = useParams<{ groupId: string }>()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const { addToast } = useToast()

  // ── Data loading ──────────────────────────────────────────────────────────

  const {
    data: group,
    isLoading: groupLoading,
    error: groupError,
  } = useQuery({
    queryKey: ['recording-group', groupId],
    queryFn: () => fetchRecordingGroup(groupId!),
    enabled: !!groupId,
  })

  const streamQueries = useQueries({
    queries: (group?.members ?? []).map(m => ({
      queryKey: ['activity-streams', m.activity_id, 'stored'],
      queryFn: () => fetchActivityStreams(m.activity_id, { values: 'stored' }),
      enabled: !!group,
    })),
  })

  const activityQueries = useQueries({
    queries: (group?.members ?? []).map(m => ({
      queryKey: ['activity', m.activity_id],
      queryFn: () => fetchActivity(m.activity_id),
      enabled: !!group,
    })),
  })

  // ── Build SourceInfo[] ────────────────────────────────────────────────────

  const sources = useMemo<SourceInfo[]>(() => {
    if (!group) return []
    return (group.members ?? []).map((m, i) => ({
      id: m.activity_id,
      label: m.source_device ?? m.source ?? t('workshopOperations.recordingGroup.sourceNumber', { number: i + 1 }),
      color: getSourceColor(i),
      activity: activityQueries[i]?.data,
      streams: streamQueries[i]?.data,
    }))
  }, [group, activityQueries, streamQueries, t])

  // ── Mutations ─────────────────────────────────────────────────────────────

  const [isFullscreen, setIsFullscreen] = useState(false)
  const [dissolveConfirm, setDissolveConfirm] = useState(false)

  const openFullscreen = useCallback(() => setIsFullscreen(true), [])
  const closeFullscreen = useCallback(() => setIsFullscreen(false), [])

  useEscapeKey(closeFullscreen, isFullscreen)

  // Lock body scroll when fullscreen is active
  useEffect(() => {
    if (!isFullscreen) return
    const prev = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => {
      document.body.style.overflow = prev
    }
  }, [isFullscreen])

  const setPrimaryMutation = useMutation({
    // Without an activity the automatic rule chooses.
    mutationFn: ({ activityId }: { activityId: string | null }) =>
      activityId ? setGroupPrimary(groupId!, activityId) : setGroupPrimaryAuto(groupId!),
    onMutate: async ({ activityId }) => {
      await queryClient.cancelQueries({ queryKey: ['recording-group', groupId] })
      const previous = queryClient.getQueryData<RecordingGroup>(['recording-group', groupId])
      if (activityId) {
        queryClient.setQueryData<RecordingGroup>(
          ['recording-group', groupId],
          old => old && { ...old, primary_activity_id: activityId, primary_choice: 'user' },
        )
      }
      return { previous }
    },
    onSuccess: (_data, { activityId }) => {
      addToast({
        type: 'success',
        title: activityId
          ? t('workshopOperations.recordingGroup.toasts.primarySet')
          : t('workshopOperations.recordingGroup.toasts.primaryAutomatic'),
      })
    },
    onError: (err, _vars, context) => {
      if (context?.previous !== undefined) {
        queryClient.setQueryData(['recording-group', groupId], context.previous)
      }
      const text = recordingGroupErrorText(err, t, {
        title: t('workshopOperations.recordingGroup.toasts.primarySetFailed'),
      })
      addToast({ type: 'error', ...text, duration: 0 })
    },
    onSettled: () => {
      // Soft background refetch — does not block UI.
      invalidateAfterFusion(queryClient, { recordingGroupId: groupId })
    },
  })

  const setSportTypeMutation = useMutation({
    mutationFn: (sport: RecordingGroupSportPayload) => setGroupSportType(groupId!, sport),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ['recording-group', groupId] })
      addToast({ type: 'success', title: t('workshopOperations.recordingGroup.toasts.sportUpdated') })
    },
    onError: () => {
      addToast({ type: 'error', title: t('workshopOperations.recordingGroup.toasts.sportSaveFailed'), duration: 0 })
    },
  })

  const dissolveMutation = useMutation({
    mutationFn: () => dissolveRecordingGroup(groupId!),
    onSuccess: () => {
      invalidateAfterFusion(queryClient, { regroupedIds: group?.members.map(m => m.activity_id) })
      // The group is gone: this page must not ask for it again.
      void queryClient.invalidateQueries({ queryKey: ['recording-group', groupId], refetchType: 'none' })
      addToast({ type: 'success', title: t('workshopOperations.recordingGroup.toasts.groupDissolved') })
      navigate('/activities')
    },
    onError: err => {
      const text = recordingGroupErrorText(err, t, {
        title: t('workshopOperations.recordingGroup.toasts.groupDissolveFailed'),
      })
      addToast({ type: 'error', ...text, duration: 0 })
    },
  })

  // ── Sport type conflict detection ─────────────────────────────────────────

  const uniqueSportChoices = useMemo<SportConflictChoice[]>(() => {
    if (!group) return []
    const choices = new Map<string, SportConflictChoice>()
    for (const m of group.members) {
      if (m.sport_type === 'multisport') continue
      const suffix = [m.is_electric ? 'e' : '', m.is_indoor ? 'i' : '', m.is_virtual ? 'v' : '']
        .filter(Boolean)
        .join('')
      const key = `${m.sport_type}:${m.sub_type ?? ''}:${suffix}`
      choices.set(key, {
        key,
        sportType: m.sport_type,
        subType: m.sub_type,
        isElectric: m.is_electric,
        isIndoor: m.is_indoor,
        isVirtual: m.is_virtual,
      })
    }
    return [...choices.values()]
  }, [group])

  const hasSportTypeConflict = uniqueSportChoices.length > 1
  const selectedSportChoiceKey =
    uniqueSportChoices.find(
      choice =>
        choice.sportType === group?.sport_type &&
        (choice.subType ?? null) === (group?.sub_type ?? null) &&
        !!choice.isElectric === !!group?.is_electric &&
        !!choice.isIndoor === !!group?.is_indoor &&
        !!choice.isVirtual === !!group?.is_virtual,
    )?.key ?? null

  // ── Header info ───────────────────────────────────────────────────────────

  const primaryMember = group?.members.find(m => m.activity_id === group.primary_activity_id) ?? group?.members[0]

  // ── Loading / Error states ────────────────────────────────────────────────

  if (groupLoading) {
    return (
      <div className="flex items-center justify-center h-64">
        <div className="h-8 w-8 animate-spin rounded-full border-4 border-neutral-300 border-t-accent-DEFAULT" />
      </div>
    )
  }

  if (groupError || !group) {
    return (
      <div className="max-w-4xl mx-auto px-6 py-8">
        <p className="text-red-600 dark:text-red-400">{t('workshopOperations.recordingGroup.loadFailed')}</p>
        <Link to="/activities" className="text-accent-DEFAULT text-sm hover:underline mt-2 inline-block">
          {t('workshopOperations.recordingGroup.backToActivities')}
        </Link>
      </div>
    )
  }

  // ── Render ────────────────────────────────────────────────────────────────

  const memberCount = group.members.length

  return (
    <SourcesProvider sources={sources}>
      <div className="max-w-6xl mx-auto px-6 py-8">
        {/* Back link */}
        <Link to="/activities" className="text-accent-DEFAULT text-sm hover:underline">
          {t('workshopOperations.recordingGroup.activities')}
        </Link>

        {/* Header */}
        <div className="flex items-center gap-3 mt-2 mb-6 flex-wrap">
          <h1 className="text-2xl font-bold text-neutral-900 dark:text-neutral-100">
            {primaryMember
              ? `${sportDetailLabel(primaryMember.sport_type, primaryMember.sub_type, language)} · ${formatDate(primaryMember.started_at, i18n.language)}`
              : t('workshopOperations.recordingGroup.title')}
          </h1>
          <span className="text-xs bg-accent-DEFAULT/10 text-accent-DEFAULT px-2.5 py-1 rounded-full font-semibold">
            {t('workshopOperations.recordingGroup.recordingCount', { count: memberCount })}
          </span>
        </div>

        {/* Sport type conflict banner */}
        {hasSportTypeConflict && (
          <SportConflictBanner
            choices={uniqueSportChoices}
            selectedKey={selectedSportChoiceKey}
            onSelect={choice =>
              setSportTypeMutation.mutate({
                sport_type: choice.sportType,
                sub_type: choice.subType ?? null,
                is_electric: !!choice.isElectric,
                is_indoor: !!choice.isIndoor,
                is_virtual: !!choice.isVirtual,
              })
            }
            isSaving={setSportTypeMutation.isPending}
          />
        )}

        {/* Source cards grid */}
        <div
          className={`grid gap-4 mb-6 ${
            memberCount <= 2
              ? 'grid-cols-1 sm:grid-cols-2'
              : memberCount <= 3
                ? 'grid-cols-1 sm:grid-cols-2 lg:grid-cols-3'
                : 'grid-cols-1 sm:grid-cols-2 lg:grid-cols-3'
          }`}
        >
          {group.members.map((member, i) => {
            return (
              <SourceCard
                key={member.activity_id}
                activityId={member.activity_id}
                color={getSourceColor(i)}
                primaryChoice={member.activity_id === group.primary_activity_id ? group.primary_choice : null}
                isFused={member.is_fused}
                deviceName={
                  member.recording_device_name ??
                  member.source_device ??
                  member.source ??
                  t('workshopOperations.recordingGroup.sourceNumber', { number: i + 1 })
                }
                fileFormat={member.original_file_format}
                fieldCount={member.field_richness}
                distanceM={member.distance_m}
                durationS={member.elapsed_time_s}
                sportType={member.sport_type}
                subType={member.sub_type}
                isElectric={member.is_electric}
                isIndoor={member.is_indoor}
                isVirtual={member.is_virtual}
                onSetPrimary={() => setPrimaryMutation.mutate({ activityId: member.activity_id })}
                onChooseAutomatically={() => setPrimaryMutation.mutate({ activityId: null })}
                isSettingPrimary={setPrimaryMutation.isPending}
              />
            )
          })}
        </div>

        {/* Map + Stream chart */}
        <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 mb-6 items-stretch">
          {/* Map — stretches to full grid row height */}
          <div className="h-full min-h-[288px]">
            <MultiTrackMap height="100%" showHeatmap={false} />
          </div>

          {/* Stream chart — same height as map, maximize button in header */}
          <div className="h-full min-h-[288px] flex flex-col">
            <StreamChartContainer
              chartHeight={180}
              className="flex-1"
              headerRight={
                <button
                  onClick={openFullscreen}
                  title={t('workshopOperations.recordingGroup.maximizeTitle')}
                  className="flex items-center gap-1.5 text-xs text-neutral-500 hover:text-neutral-800 dark:text-neutral-400 dark:hover:text-neutral-100 border border-neutral-200 dark:border-neutral-700 hover:border-neutral-400 dark:hover:border-neutral-500 rounded px-2.5 py-1 transition-colors cursor-pointer"
                >
                  <svg
                    xmlns="http://www.w3.org/2000/svg"
                    viewBox="0 0 20 20"
                    fill="currentColor"
                    className="w-3.5 h-3.5"
                  >
                    <path d="M13.28 7.78l3.22-3.22v2.69a.75.75 0 001.5 0v-4.5a.75.75 0 00-.75-.75h-4.5a.75.75 0 000 1.5h2.69l-3.22 3.22a.75.75 0 001.06 1.06zM2 17.25v-4.5a.75.75 0 011.5 0v2.69l3.22-3.22a.75.75 0 011.06 1.06L4.56 16.5h2.69a.75.75 0 010 1.5h-4.5a.75.75 0 01-.75-.75z" />
                  </svg>
                  {t('workshopOperations.recordingGroup.maximize')}
                </button>
              }
            />
          </div>
        </div>

        {/* Fullscreen overlay — map on top, chart at bottom */}
        {isFullscreen &&
          createPortal(
            <div className="fixed inset-0 z-50 flex flex-col bg-black">
              {/* Map fills top */}
              <div className="relative flex-1 min-h-0">
                <MultiTrackMap
                  height="100%"
                  className="!rounded-none !border-0"
                  showHeatmap={false}
                  onClose={closeFullscreen}
                />
              </div>
              {/* Chart strip at bottom */}
              <div className="flex-none bg-white/90 dark:bg-neutral-900/90 backdrop-blur-sm border-t border-neutral-200/50 dark:border-neutral-700/50">
                <StreamChartContainer chartHeight={200} />
              </div>
            </div>,
            document.body,
          )}

        {/* Summary table */}
        <div className="mb-8">
          <ComparisonSummaryTable metricColumnLabel={t('workshopOperations.recordingGroup.metric')} />
        </div>

        {/* Actions */}
        <div className="flex items-center justify-between gap-4 flex-wrap">
          {/* Fuse button (left, primary orange) */}
          <button
            onClick={() => navigate(`/fusion?group=${groupId}`)}
            className="bg-accent-DEFAULT hover:bg-accent-600 text-white px-5 py-2.5 rounded-lg text-sm font-semibold transition-colors cursor-pointer"
          >
            {t('workshopOperations.fusion.title')}
          </button>

          {/* Dissolve group button (right, red outline + inline confirm) */}
          {dissolveConfirm ? (
            <div className="flex items-center gap-2">
              <span className="text-sm text-neutral-600 dark:text-neutral-400">
                {t('workshopOperations.recordingGroup.confirmDissolve')}
              </span>
              <button
                onClick={() => {
                  dissolveMutation.mutate()
                  setDissolveConfirm(false)
                }}
                disabled={dissolveMutation.isPending}
                className="px-3 py-1.5 rounded-lg text-sm font-medium bg-red-600 hover:bg-red-700 text-white disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
              >
                {dissolveMutation.isPending
                  ? t('workshopOperations.recordingGroup.dissolving')
                  : t('workshopOperations.recordingGroup.confirmDissolveYes')}
              </button>
              <button
                onClick={() => setDissolveConfirm(false)}
                className="px-3 py-1.5 rounded-lg text-sm font-medium border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
              >
                {t('common.cancel')}
              </button>
            </div>
          ) : (
            <button
              className="border border-red-400 text-red-600 hover:bg-red-50 dark:hover:bg-red-950/20 dark:text-red-400 dark:border-red-700 px-5 py-2.5 rounded-lg text-sm font-semibold transition-colors cursor-pointer"
              onClick={() => setDissolveConfirm(true)}
            >
              {t('workshopOperations.recordingGroup.dissolveGroup')}
            </button>
          )}
        </div>
      </div>
    </SourcesProvider>
  )
}
