import { useEffect, useId, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { AlertCircle, Pencil } from 'lucide-react'
import { fetchSegment, type Segment, type SegmentVersionPeriod } from '@/api/segments'
import DifficultyBadge from '@/components/DifficultyBadge'
import { Spinner } from '@/components/ui/Spinner'
import { ConflictNoticeBanner } from '@/components/segment-editor/ConflictNoticeBanner'
import { SegmentChangeQuestion } from '@/components/segment-editor/SegmentChangeQuestion'
import type { SegType } from '@/components/segment-editor/constants'
import {
  formatSurfaceLabel,
  isSegType,
  versionConflict,
  type ConflictDetails,
} from '@/components/segment-editor/segmentEdits'
import {
  useSegmentChangeMutation,
  useSegmentConflictReload,
} from '@/components/segment-editor/useSegmentChangeMutation'
import { formatVersionListPeriod } from '@/lib/segmentVersionPeriod'
import type { SegmentVersionHistory } from './useSegmentVersionHistory'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { SegmentSnapshotLoadModal, SegmentVersionEditDialog } from './SegmentVersionEditDialog'

export type VersionTimelineItem =
  | {
      kind: 'version'
      version: SegmentVersionPeriod
      previous: SegmentVersionPeriod | null
    }
  | {
      kind: 'gap'
      key: string
      from: string | null
      until: string | null
    }

/**
 * Builds the chronological timeline with explicit gap entries between versions
 * and after an ended final version, then reverses it so the newest entry comes first.
 */
export function buildVersionTimeline(versions: readonly SegmentVersionPeriod[]): VersionTimelineItem[] {
  const chronological: VersionTimelineItem[] = []
  for (let i = 0; i < versions.length; i++) {
    const version = versions[i]
    const previous = i > 0 ? versions[i - 1] : null
    if (previous?.valid_until_at && version.valid_from_at) {
      const prevEndMs = Date.parse(previous.valid_until_at)
      const nextStartMs = Date.parse(version.valid_from_at)
      if (!Number.isNaN(prevEndMs) && !Number.isNaN(nextStartMs) && prevEndMs < nextStartMs) {
        chronological.push({
          kind: 'gap',
          key: `gap-${previous.id}-${version.id}`,
          from: previous.valid_until_at,
          until: version.valid_from_at,
        })
      }
    }
    chronological.push({ kind: 'version', version, previous })
  }
  const last = versions.at(-1)
  if (last?.valid_until_at) {
    chronological.push({
      kind: 'gap',
      key: `gap-after-${last.id}`,
      from: last.valid_until_at,
      until: null,
    })
  }
  return chronological.reverse()
}

async function loadManualChangeSnapshot(segmentId: string): Promise<Segment> {
  const segment = await fetchSegment(segmentId)
  if (!segment.state) {
    throw new Error('missing segment edit state')
  }
  return segment
}

function ManualSegmentChangeDialog({ segmentId, onClose }: { segmentId: string; onClose: () => void }) {
  const { t } = useTranslation()
  const opening = useId()

  // Snapshot per opening so background refreshes cannot swap the edit state.
  const snapshot = useQuery({
    queryKey: ['segment', segmentId, 'manual-version', opening],
    queryFn: () => loadManualChangeSnapshot(segmentId),
    staleTime: 'static',
    gcTime: 0,
    retry: false,
  })

  if (!snapshot.data) {
    return (
      <SegmentSnapshotLoadModal
        title={t('segmentEdit.change.way.title')}
        isError={snapshot.isError}
        onClose={onClose}
        onRetry={() => void snapshot.refetch()}
      />
    )
  }

  return <ManualSegmentChangeForm initialSegment={snapshot.data} onClose={onClose} />
}

function ManualSegmentChangeForm({ initialSegment, onClose }: { initialSegment: Segment; onClose: () => void }) {
  const [baseline, setBaseline] = useState<Segment>(initialSegment)
  const [conflictDetails, setConflictDetails] = useState<ConflictDetails | null>(null)

  const conflictReload = useSegmentConflictReload(
    () => loadManualChangeSnapshot(baseline.id),
    fresh => {
      setConflictDetails(versionConflict(baseline, fresh, false))
      setBaseline(fresh)
      changeMut.rebaseManualQuestion(fresh)
    },
  )

  const changeMut = useSegmentChangeMutation({
    segmentId: baseline.id,
    getState: () => baseline.state,
    initialManualBaseline: initialSegment,
    onSuccess: () => onClose(),
    onConflict: () => {
      setConflictDetails({})
      void conflictReload.reload()
    },
    closeQuestionOnZoneConfirm: false,
  })

  if (!changeMut.question || !changeMut.questionDraft) return null

  const segType: SegType = isSegType(baseline.segment_type) ? baseline.segment_type : 'standard'

  return (
    <SegmentChangeQuestion
      refusal={changeMut.question.refusal}
      manualOnly
      segmentType={segType}
      draft={changeMut.questionDraft}
      onDraftChange={changeMut.updateDraft}
      serverDateError={changeMut.serverDateError}
      saveError={changeMut.questionSaveError}
      banner={
        conflictDetails ? (
          <ConflictNoticeBanner
            details={conflictDetails}
            reloading={conflictReload.reloading}
            reloadError={conflictReload.reloadError}
            onRetry={() => void conflictReload.reload()}
          />
        ) : undefined
      }
      submitDisabled={conflictReload.reloadError}
      isPending={changeMut.isPending || conflictReload.reloading}
      onAnswer={change => {
        setConflictDetails(null)
        changeMut.answerQuestion(change)
      }}
      onBack={onClose}
    />
  )
}

function VersionMetadataBadges({
  version,
  previous,
}: {
  version: SegmentVersionPeriod
  previous: SegmentVersionPeriod | null
}) {
  const { t } = useTranslation()
  const surfaceLabel = formatSurfaceLabel(version.surface, t)
  const hasDifficulty = Boolean(version.sac_scale || version.mtb_scale || version.difficulty_color)
  const directionChanged = previous !== null && Boolean(version.reversed) !== Boolean(previous.reversed)

  if (!surfaceLabel && !hasDifficulty && !directionChanged && previous === null) return null

  return (
    <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-xs text-neutral-600 dark:text-neutral-400">
      {surfaceLabel && (
        <span className="rounded bg-neutral-100 dark:bg-neutral-800 px-1.5 py-0.5 text-neutral-700 dark:text-neutral-300">
          {surfaceLabel}
        </span>
      )}
      {hasDifficulty && (
        <DifficultyBadge sac={version.sac_scale} mtb={version.mtb_scale} color={version.difficulty_color} />
      )}
      {directionChanged && (
        <span className="rounded bg-amber-50 dark:bg-amber-950/40 border border-amber-200 dark:border-amber-800 px-1.5 py-0.5 text-amber-800 dark:text-amber-200">
          {t('segmentDetail.versions.reversed')}
        </span>
      )}
      {previous !== null && (
        <span>
          {version.comparable_with_previous
            ? t('segmentDetail.versions.comparableWithPrevious')
            : t('segmentDetail.versions.notComparableWithPrevious')}
        </span>
      )}
    </div>
  )
}

function VersionTimelineRow({
  item,
  allStarts,
  periodOpts,
  controls,
  canEdit,
  onEdit,
  registerEditButton,
}: {
  item: VersionTimelineItem
  allStarts: (string | null)[]
  periodOpts: { timeZone: string; locale: string }
  controls: SegmentVersionHistory['controls']
  canEdit: boolean
  onEdit: (versionId: string) => void
  registerEditButton: (versionId: string, el: HTMLButtonElement | null) => void
}) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  if (item.kind === 'gap') {
    return (
      <li className="py-3 first:pt-0 last:pb-0 min-w-0">
        <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1 text-sm text-neutral-500 dark:text-neutral-400">
          <span className="font-medium text-neutral-700 dark:text-neutral-300">
            {t('segmentDetail.versions.noValidVersion')}
          </span>
          <span>{formatVersionListPeriod(item, allStarts, t, periodOpts)}</span>
        </div>
      </li>
    )
  }

  const { version, previous } = item
  const showing = controls.selectedId === version.id
  const busy = controls.loadingId === version.id
  return (
    <li className="py-3 first:pt-0 last:pb-0 flex flex-col sm:flex-row sm:items-start sm:justify-between gap-2 min-w-0">
      <div className="min-w-0 flex-1 space-y-1.5">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <span className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
            {t('segmentDetail.versions.versionNumber', { position: version.position })}
          </span>
          {version.is_current && (
            <span className="rounded-full bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15 px-2 py-0.5 text-[11px] font-medium text-accent-DEFAULT">
              {t('segmentsList.leaderboard.current')}
            </span>
          )}
          <span className="text-sm text-neutral-600 dark:text-neutral-400">
            {formatVersionListPeriod(
              { from: version.valid_from_at, until: version.valid_until_at },
              allStarts,
              t,
              periodOpts,
            )}
          </span>
          {version.distance_m != null && (
            <span className="text-sm tabular-nums text-neutral-700 dark:text-neutral-300">
              {formatDistanceCompact(version.distance_m, 2)}
            </span>
          )}
        </div>

        <VersionMetadataBadges version={version} previous={previous} />

        {controls.courses.has(version.id) && (
          <button
            type="button"
            aria-pressed={showing}
            aria-busy={busy}
            disabled={busy}
            aria-controls="segment-map"
            onClick={event => controls.toggle(version.id, event.currentTarget)}
            className="inline-flex min-h-11 max-w-full items-center gap-2 rounded-lg px-2 text-sm text-neutral-800 hover:bg-neutral-100 dark:text-neutral-100 dark:hover:bg-neutral-800 cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT aria-pressed:bg-sky-100 dark:aria-pressed:bg-sky-950"
          >
            <span
              className="w-6 shrink-0 border-t-[3px] border-dashed border-sky-700 dark:border-sky-300"
              aria-hidden
            />
            {busy && <Spinner />}
            {t(showing ? 'segmentDetail.versions.hideCourse' : 'segmentDetail.versions.showCourse', {
              position: version.position,
            })}
          </button>
        )}
        {version.note && (
          <p className="text-xs text-neutral-600 dark:text-neutral-300 break-words whitespace-pre-wrap">
            {version.note}
          </p>
        )}
      </div>

      {canEdit && (
        <button
          ref={el => registerEditButton(version.id, el)}
          type="button"
          onClick={() => onEdit(version.id)}
          aria-label={t('segmentDetail.versions.editAria', { position: version.position })}
          className="self-start sm:self-auto shrink-0 inline-flex items-center gap-1.5 cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-2.5 py-1 text-xs font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT transition-colors"
        >
          <Pencil className="h-3.5 w-3.5" aria-hidden />
          {t('segmentDetail.actions.edit')}
        </button>
      )}
    </li>
  )
}

function VersionListContent({
  isLoading,
  isError,
  isFetching,
  hasData,
  timeline,
  allStarts,
  periodOpts,
  controls,
  canEdit,
  onRetry,
  onEdit,
  registerEditButton,
}: {
  isLoading: boolean
  isError: boolean
  isFetching: boolean
  hasData: boolean
  timeline: VersionTimelineItem[]
  allStarts: (string | null)[]
  periodOpts: { timeZone: string; locale: string }
  controls: SegmentVersionHistory['controls']
  canEdit: boolean
  onRetry: () => void
  onEdit: (versionId: string) => void
  registerEditButton: (versionId: string, el: HTMLButtonElement | null) => void
}) {
  const { t } = useTranslation()
  if (isLoading && !hasData) {
    return (
      <p role="status" className="flex items-center gap-2 text-sm text-neutral-500 dark:text-neutral-400">
        <Spinner />
        {t('common.loading')}
      </p>
    )
  }
  return (
    <div className="space-y-3">
      {isError && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-red-200 dark:border-red-800 bg-red-50 dark:bg-red-950/30 px-3 py-2 text-sm text-red-800 dark:text-red-200"
        >
          <span className="flex items-center gap-2">
            <AlertCircle className="h-4 w-4 shrink-0" aria-hidden />
            {t('segmentDetail.versions.loadError')}
          </span>
          <button
            type="button"
            onClick={onRetry}
            disabled={isFetching}
            className="cursor-pointer rounded-lg border border-red-300 dark:border-red-700 px-2.5 py-1 text-xs font-medium text-red-800 dark:text-red-200 hover:bg-red-100 dark:hover:bg-red-900/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT transition-colors disabled:opacity-50"
          >
            {t('common.retry')}
          </button>
        </div>
      )}
      {hasData && timeline.length === 0 && (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('segmentDetail.versions.noValidVersion')}</p>
      )}
      {hasData && timeline.length > 0 && (
        <ol className="divide-y divide-neutral-200 dark:divide-neutral-800">
          {timeline.map(item => (
            <VersionTimelineRow
              key={item.kind === 'gap' ? item.key : item.version.id}
              item={item}
              allStarts={allStarts}
              periodOpts={periodOpts}
              controls={controls}
              canEdit={canEdit}
              onEdit={onEdit}
              registerEditButton={registerEditButton}
            />
          ))}
        </ol>
      )}
    </div>
  )
}

interface SegmentVersionsSectionProps {
  segment: Segment
  history: SegmentVersionHistory
  ownRun: boolean
}

export function SegmentVersionsSection({ segment, history, ownRun }: SegmentVersionsSectionProps) {
  const { t } = useTranslation()
  const { unsupported, isOwner, versionsQuery, versions, periodOpts, allStarts, controls } = history
  const [editingVersionId, setEditingVersionId] = useState<string | null>(null)
  const [showManualChange, setShowManualChange] = useState(false)
  const [pendingFocusTarget, setPendingFocusTarget] = useState<{ versionId: string | null } | null>(null)
  const headingRef = useRef<HTMLHeadingElement>(null)
  const editButtonRefs = useRef(new Map<string, HTMLButtonElement>())

  function registerEditButton(versionId: string, el: HTMLButtonElement | null) {
    if (el) {
      editButtonRefs.current.set(versionId, el)
    } else {
      editButtonRefs.current.delete(versionId)
    }
  }

  // After removing a version its trigger button disappears; hand focus to the previous version's edit button or section heading.
  useEffect(() => {
    if (editingVersionId !== null || pendingFocusTarget === null) return
    const nextButton = pendingFocusTarget.versionId ? editButtonRefs.current.get(pendingFocusTarget.versionId) : null
    ;(nextButton ?? headingRef.current)?.focus()
    setPendingFocusTarget(null)
  }, [editingVersionId, pendingFocusTarget])

  const canEdit = isOwner && !segment.versions_read_only

  if (unsupported) return null

  const hasData = versionsQuery.data !== undefined
  const hiddenForNonOwner = !isOwner && (versionsQuery.isLoading || (hasData && versions.length < 2))
  if (hiddenForNonOwner) return null

  const timeline = buildVersionTimeline(versions)

  return (
    <section
      aria-labelledby="segment-versions-heading"
      className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden bg-white dark:bg-neutral-900"
    >
      <div className="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-2 px-4 py-3 bg-neutral-50 dark:bg-neutral-900/60 border-b border-neutral-200 dark:border-neutral-800">
        <h2
          ref={headingRef}
          id="segment-versions-heading"
          tabIndex={-1}
          className="text-sm font-semibold text-neutral-900 dark:text-neutral-100 focus:outline-none"
        >
          {t('segmentDetail.versions.title')}
        </h2>
        {canEdit && (
          <button
            type="button"
            onClick={() => setShowManualChange(true)}
            className="self-start sm:self-auto cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 text-xs font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT transition-colors"
          >
            {t('segmentEdit.fields.newVersion')}
          </button>
        )}
      </div>

      <div className="p-4 space-y-3">
        {ownRun && (
          <p role="status" className="text-sm text-neutral-600 dark:text-neutral-300">
            {t('segmentDetail.comparison.recalculating')}
          </p>
        )}

        <VersionListContent
          isLoading={versionsQuery.isLoading}
          isError={versionsQuery.isError || history.geometryError}
          isFetching={versionsQuery.isFetching}
          hasData={hasData}
          controls={controls}
          timeline={timeline}
          allStarts={allStarts}
          periodOpts={periodOpts}
          canEdit={canEdit}
          onRetry={() => void (history.geometryError ? history.retryGeometry() : versionsQuery.refetch())}
          onEdit={setEditingVersionId}
          registerEditButton={registerEditButton}
        />
      </div>

      {editingVersionId && (
        <SegmentVersionEditDialog
          segmentId={segment.id}
          versionId={editingVersionId}
          onClose={() => setEditingVersionId(null)}
          onRemoved={previousVersionId => {
            setPendingFocusTarget({ versionId: previousVersionId })
            setEditingVersionId(null)
          }}
        />
      )}

      {showManualChange && (
        <ManualSegmentChangeDialog segmentId={segment.id} onClose={() => setShowManualChange(false)} />
      )}
    </section>
  )
}
