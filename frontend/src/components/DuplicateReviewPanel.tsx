import { useState, useRef, useEffect } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQueries } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { useToast } from '@/lib/toast'
import { type RecordingGroup, type RecordingGroupMember } from '@/api/types'
import { dissolveRecordingGroup } from '@/api/recordingGroups'
import { fetchActivityStreams } from '@/api/activities'
import { sportDetailLabel, sportColor } from '@/lib/sportTaxonomy'
import { sportModifierSuffix } from '@/lib/sportModifiers'
import { isSupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { fmtDist } from '@/lib/format'
import { getSourceColor } from '@/lib/comparisonColors'
import { deviceLabel } from '@/lib/deviceUtils'
import QueueMiniMap, { type MiniMapTrack } from '@/components/fusion/QueueMiniMap'
import SportConflictBanner, { type SportConflictChoice } from '@/components/fusion/SportConflictBanner'

interface DuplicateReviewPanelProps {
  groups: RecordingGroup[]
  onDone: () => void
}

function sportBadgeClass(sportType: string): string {
  const color = sportColor(sportType)
  // Map known sport colors to Tailwind badge classes
  const map: Record<string, string> = {
    '#F97316': 'bg-orange-100 text-orange-700',
    '#3B82F6': 'bg-blue-100 text-blue-700',
    '#22C55E': 'bg-green-100 text-green-700',
    '#EF4444': 'bg-red-100 text-red-700',
    '#8B5CF6': 'bg-purple-100 text-purple-700',
    '#EC4899': 'bg-pink-100 text-pink-700',
    '#06B6D4': 'bg-cyan-100 text-cyan-700',
    '#6B7280': 'bg-gray-100 text-gray-700',
  }
  return map[color] ?? 'bg-gray-100 text-gray-700'
}

function overlapBadgeText(members: RecordingGroupMember[], t: TFunction): string {
  // We don't have overlap data on member level — show count-based info
  return t('workshopOperations.duplicateReview.recordingCount', { count: members.length })
}

function timeDiffText(members: RecordingGroupMember[], t: TFunction): string {
  if (members.length < 2) return ''
  const times = members.map(m => new Date(m.started_at).getTime())
  const minT = Math.min(...times)
  const maxT = Math.max(...times)
  const diffMin = Math.round((maxT - minT) / 60000)
  return t('workshopOperations.duplicateReview.timeDifference', { count: diffMin })
}

function sportChoice(member: RecordingGroupMember): SportConflictChoice {
  const suffix = [member.is_electric ? 'e' : '', member.is_indoor ? 'i' : '', member.is_virtual ? 'v' : '']
    .filter(Boolean)
    .join('')
  return {
    key: `${member.sport_type}:${member.sub_type ?? ''}:${suffix}`,
    sportType: member.sport_type,
    subType: member.sub_type,
    isElectric: member.is_electric,
    isIndoor: member.is_indoor,
    isVirtual: member.is_virtual,
  }
}

function uniqueSportChoices(members: RecordingGroupMember[]): SportConflictChoice[] {
  const choices = new Map<string, SportConflictChoice>()
  for (const member of members) {
    if (member.sport_type === 'multisport') continue
    const choice = sportChoice(member)
    choices.set(choice.key, choice)
  }
  return [...choices.values()]
}

function SportBadge({ member }: { member: RecordingGroupMember }) {
  const { i18n } = useTranslation()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  const suffix = sportModifierSuffix(
    {
      isElectric: member.is_electric,
      isIndoor: member.is_indoor,
      isVirtual: member.is_virtual,
    },
    language,
  )
  return (
    <span className={`text-xs px-1.5 py-0.5 rounded font-medium ${sportBadgeClass(member.sport_type)}`}>
      {sportDetailLabel(member.sport_type, member.sub_type, language)}
      {suffix && <span className="ml-1 uppercase">{suffix}</span>}
    </span>
  )
}

interface GroupCardProps {
  member: RecordingGroupMember
  isRichest: boolean
}

function GroupCard({ member, isRichest }: GroupCardProps) {
  const { t, i18n } = useTranslation()
  const dl = deviceLabel(
    member.recording_device_name ?? member.source_device,
    member.source,
    member.original_file_format,
  )

  return (
    <div
      className={`flex-1 min-w-0 border rounded-lg p-3 ${
        isRichest
          ? 'border-neutral-200 dark:border-neutral-700 bg-orange-50/40 dark:bg-orange-900/10'
          : 'border-neutral-200 dark:border-neutral-700'
      }`}
    >
      {/* First line: "more data" spacer + sport badge, keeping all cards the same height. */}
      <div className="flex items-center justify-between mb-1.5">
        {isRichest ? (
          <span className="text-xs text-accent-DEFAULT dark:text-orange-400 font-semibold">
            {t('workshopOperations.duplicateReview.moreData')}
          </span>
        ) : (
          <span className="text-xs invisible" aria-hidden="true">
            {t('workshopOperations.duplicateReview.moreData')}
          </span>
        )}
        <SportBadge member={member} />
      </div>

      <p className="font-semibold text-sm text-neutral-900 dark:text-neutral-100 truncate">
        {member.display_title ?? member.title}
      </p>
      <p className="text-xs text-neutral-500 dark:text-neutral-400">
        {new Date(member.started_at).toLocaleString(i18n.language, { dateStyle: 'short', timeStyle: 'short' })}
      </p>
      <p className="text-xs text-neutral-500 dark:text-neutral-400">
        {fmtDist(member.distance_m)} ·{' '}
        {t('workshopOperations.duplicateReview.fieldCount', { count: member.field_richness })}
      </p>
      <p className="text-xs text-neutral-400 dark:text-neutral-500 truncate mt-1">
        {dl ?? <span className="invisible">—</span>}
      </p>
    </div>
  )
}

interface GroupItemProps {
  group: RecordingGroup
  onDissolved: () => void
}

function GroupItem({ group, onDissolved }: GroupItemProps) {
  const navigate = useNavigate()
  const { addToast } = useToast()
  const { t } = useTranslation()
  const [dissolving, setDissolving] = useState(false)
  const [selectedSport, setSelectedSport] = useState<string | null>(null)

  // Lazy-load streams only once the card scrolls into view
  const cardRef = useRef<HTMLDivElement>(null)
  const [inView, setInView] = useState(false)
  useEffect(() => {
    const el = cardRef.current
    if (!el) return
    const observer = new IntersectionObserver(
      ([entry]) => {
        if (entry.isIntersecting) {
          setInView(true)
          observer.disconnect()
        }
      },
      { rootMargin: '200px' },
    )
    observer.observe(el)
    return () => observer.disconnect()
  }, [])

  const gpsMembers = (group.members ?? []).filter(m => m.has_gps)
  const streamQueries = useQueries({
    queries: gpsMembers.map(m => ({
      queryKey: ['activity-streams', m.activity_id, 'stored'],
      queryFn: () => fetchActivityStreams(m.activity_id, { values: 'stored' }),
      enabled: inView,
      staleTime: 5 * 60 * 1000,
    })),
  })

  const tracks: MiniMapTrack[] = (group.members ?? []).map((m, i) => {
    const gpsIdx = gpsMembers.findIndex(gm => gm.activity_id === m.activity_id)
    const points =
      gpsIdx >= 0
        ? (streamQueries[gpsIdx]?.data ?? [])
            .filter(p => p.lat != null && p.lng != null)
            .map(p => ({ lat: p.lat!, lng: p.lng! }))
        : []
    return {
      points,
      color: getSourceColor(i),
      label:
        deviceLabel(m.recording_device_name ?? m.source_device, m.source, m.original_file_format) ??
        t('workshopOperations.duplicateReview.recordingNumber', { number: i + 1 }),
    }
  })

  const members = group.members ?? []

  // Sort members by field_richness descending — richest first
  const sorted = [...members].sort((a, b) => b.field_richness - a.field_richness)
  const richestId = sorted[0]?.activity_id

  const sportChoices = uniqueSportChoices(members)
  const hasSportConflict = sportChoices.length > 1

  // Editor disabled when sport conflict unresolved
  const editorDisabled = hasSportConflict && !selectedSport
  const selectedSportChoice = sportChoices.find(choice => choice.key === selectedSport)

  async function handleDissolve() {
    setDissolving(true)
    try {
      await dissolveRecordingGroup(group.id)
      onDissolved()
    } catch {
      addToast({
        type: 'error',
        title: t('workshopOperations.duplicateReview.toasts.dissolveFailedTitle'),
        message: t('workshopOperations.duplicateReview.toasts.dissolveFailedMessage'),
      })
    } finally {
      setDissolving(false)
    }
  }

  // Cards: up to 3 per row, then grid-cols-3 for ≥4
  const useGrid = members.length > 3

  const timeDiff = timeDiffText(members, t)

  return (
    <div
      ref={cardRef}
      className="bg-white dark:bg-neutral-900 rounded-xl border border-neutral-200 dark:border-neutral-800 p-5 mb-6 shadow-sm"
    >
      {/* Header */}
      <div className="flex items-center gap-3 mb-4">
        <span className="text-xs bg-green-100 dark:bg-green-900/30 text-green-700 dark:text-green-400 px-2 py-0.5 rounded-full font-semibold">
          {overlapBadgeText(members, t)}
        </span>
        <span className="text-neutral-400 text-xs">
          {timeDiff && `· ${timeDiff}`}
          {` · ${t('workshopOperations.duplicateReview.recordingCount', { count: members.length })}`}
        </span>
      </div>

      {/* Activity Cards */}
      <div className={`${useGrid ? 'grid grid-cols-3' : 'flex'} gap-3 mb-4`}>
        {sorted.map(member => (
          <GroupCard key={member.activity_id} member={member} isRichest={member.activity_id === richestId} />
        ))}
      </div>

      {/* Sport conflict warning */}
      {hasSportConflict && (
        <SportConflictBanner
          choices={sportChoices}
          selectedKey={selectedSport}
          onSelect={choice => setSelectedSport(choice.key)}
        />
      )}

      {/* Mini-Map */}
      <div className="mb-4">
        <QueueMiniMap tracks={tracks} height={112} />
      </div>

      {/* Buttons */}
      <div className="flex gap-3">
        <button
          onClick={() => navigate(`/activities/group/${group.id}`)}
          className="flex-1 bg-accent-DEFAULT hover:bg-accent-600 text-white py-2.5 rounded-lg text-sm font-medium transition-colors cursor-pointer"
        >
          {t('workshopOperations.duplicateReview.viewGroup')}
        </button>
        <button
          onClick={() => {
            const params = new URLSearchParams({ group: group.id })
            if (selectedSportChoice) {
              params.set('sport_type', selectedSportChoice.sportType)
              if (selectedSportChoice.subType) params.set('sub_type', selectedSportChoice.subType)
              params.set('is_electric', String(!!selectedSportChoice.isElectric))
              params.set('is_indoor', String(!!selectedSportChoice.isIndoor))
              params.set('is_virtual', String(!!selectedSportChoice.isVirtual))
            }
            navigate(`/fusion?${params.toString()}`)
          }}
          disabled={editorDisabled}
          title={editorDisabled ? t('workshopOperations.duplicateReview.chooseSportFirstTitle') : undefined}
          className="flex-1 bg-accent-DEFAULT hover:bg-accent-600 disabled:bg-neutral-300 dark:disabled:bg-neutral-700 disabled:text-neutral-500 disabled:cursor-not-allowed text-white py-2.5 rounded-lg text-sm font-medium transition-colors cursor-pointer"
        >
          {t('workshopOperations.duplicateReview.openEditor')}
        </button>
        <button
          onClick={handleDissolve}
          disabled={dissolving}
          className="flex-1 border border-neutral-300 dark:border-neutral-600 hover:bg-neutral-50 dark:hover:bg-neutral-800 text-neutral-700 dark:text-neutral-300 py-2.5 rounded-lg text-sm font-medium transition-colors cursor-pointer disabled:opacity-60"
        >
          {dissolving
            ? t('workshopOperations.duplicateReview.separating')
            : t('workshopOperations.duplicateReview.separateActivities')}
        </button>
      </div>

      {hasSportConflict && !selectedSport && (
        <p className="text-xs text-amber-600 dark:text-amber-400 mt-2 ml-1">
          {t('workshopOperations.duplicateReview.chooseSportHint')}
        </p>
      )}
    </div>
  )
}

export default function DuplicateReviewPanel({ groups, onDone }: DuplicateReviewPanelProps) {
  const { t } = useTranslation()
  const [dissolved, setDissolved] = useState<Set<string>>(new Set())

  const visible = groups.filter(g => !dissolved.has(g.id))

  if (visible.length === 0) {
    return (
      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-8 text-center">
        <p className="text-neutral-500 dark:text-neutral-400 text-sm">
          {t('workshopOperations.duplicateReview.empty')}
        </p>
      </div>
    )
  }

  return (
    <div>
      <p className="text-sm text-neutral-400 dark:text-neutral-500 mb-6">
        {t('workshopOperations.duplicateReview.groupCount', { count: visible.length })}{' '}
        {t('workshopOperations.duplicateReview.reviewInstruction')}
      </p>

      {visible.map(group => (
        <GroupItem
          key={group.id}
          group={group}
          onDissolved={() => setDissolved(prev => new Set([...prev, group.id]))}
        />
      ))}

      <div className="pt-2 mb-8">
        <button
          onClick={onDone}
          className="cursor-pointer w-full border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 rounded-lg px-4 py-2 text-sm font-medium text-neutral-600 dark:text-neutral-400 transition-colors"
        >
          {t('workshopOperations.duplicateReview.refreshList')}
        </button>
      </div>
    </div>
  )
}
