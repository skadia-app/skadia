import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type {
  WorkshopEvidence,
  WorkshopExchange,
  WorkshopOperation,
  WorkshopQuery,
  WorkshopRow,
  WorkshopTarget,
  WorkshopView,
} from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useAuthSessionRevision } from '@/lib/authSession'
import { useGearSchema } from '@/lib/gearSchema'
import { useCurrentUserId } from '@/providers/UserProvider'
import { compareChangeInstants } from '../changeTimeValue'
import { fieldClass, inputClass, mutedClass, secondaryClass } from '../controls'
import { Timeline } from '../Timeline'
import type { useWorkshopSelection } from '../selection'
import { ReferenceDate, showsReferenceDate } from '../WorkshopRange'
import { useRecords } from '../useRecords'
import { holderOf, lookup, nameOf, targetKey, uniqueRows } from '../rows'
import type { useWorkshopLinks } from '../workshopLinks'
import type { StartReview } from '../WorkshopConfirmation'
import type { HistoryIntervalContext, HistorySection, RetroactiveContext, HistoryEdit } from './types'
import { intervalGroups } from './historyGroups'
import { positionLabels } from '../positionLabels'
import { operationTargets } from './historyModel'
import { editTargetOf, operationForEdit } from '../operationEdit'
import { legacyPointLink } from '../review/legacyPoints'
import { PostingCorrection } from './PostingCorrection'
import { useCorrectionRecords } from './useCorrectionRecords'
import { WorkshopHistory } from './WorkshopHistory'
import { LoadFailed, Loading, ReadState } from '../readState'

interface HistoryPanelProps {
  gearId?: string
  partId?: string
  rows: readonly WorkshopRow[]
  selection: ReturnType<typeof useWorkshopSelection>
  links: ReturnType<typeof useWorkshopLinks>
  zone: string
  start: StartReview
  onRetroactive: (context: RetroactiveContext) => void
}

type Records = ReturnType<typeof useRecords>
type Range = Pick<WorkshopQuery, 'from' | 'through' | 'asOf' | 'activity'>

const sections: HistorySection[] = ['intervals', 'operations', 'evidence', 'audit']

export function HistoryPanel(props: HistoryPanelProps) {
  const user = useCurrentUserId()
  const session = useAuthSessionRevision()
  return <ScopedHistory key={JSON.stringify([user, session, props.gearId, props.partId])} {...props} />
}

function ScopedHistory({ gearId, partId, rows, selection, links, zone, start, onRetroactive }: HistoryPanelProps) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const [detail, setDetail] = useState<HistoryIntervalContext>()
  const [editor, setEditor] = useState<HistoryEdit | null>(null)
  const [evidenceTarget, setEvidenceTarget] = useState<WorkshopTarget>()
  const [lastValid, setLastValid] = useState<Range>()
  const { from, through, asOf, activity } = selection.range
  const valid = selection.rangeValid && selection.asOfValid
  useEffect(() => {
    if (valid) setLastValid({ from, through, asOf, activity })
  }, [valid, from, through, asOf, activity])

  const range = valid ? selection.range : lastValid
  const language = supportedLanguageFrom(i18n.language)
  const positionLabel = positionLabels(rows, schema, language)
  const scoped = Boolean(gearId || partId)
  const scope: WorkshopQuery = { view: 'history', gear: gearId, part: partId, mount: 'period' }
  const position = links.search.get('position') || undefined
  const focusedId = operationId(links.search.get('focus'))
  const requested = sections.find(item => item === links.search.get('history'))
  const base = { ...scope, ...range, position }
  const defaultSection = requested ?? (focusedId ? 'operations' : 'intervals')
  const lookupFocus = !!focusedId && !!range
  const effectiveLookup = useRecords({ ...scope, section: 'operations' }, lookupFocus)
  const focusedEffective = effectiveLookup.view?.operations.find(operation => operation.id === focusedId)
  const auditLookup = useRecords({ ...scope, section: 'audit' }, lookupFocus && !focusedEffective)
  const focusedAudit = auditLookup.view?.audit?.find(operation => operation.id === focusedId)
  const section =
    defaultSection === 'operations' &&
    focusedAudit &&
    !focusedEffective &&
    (effectiveLookup.failed || (!effectiveLookup.more && !!effectiveLookup.view))
      ? 'audit'
      : defaultSection

  // Follow deep links across pages without changing the displayed date selection.
  useFindRecord(effectiveLookup, lookupFocus && !focusedEffective)
  useFindRecord(auditLookup, lookupFocus && !focusedEffective && !focusedAudit)
  const intervals = useRecords({ ...base, section: 'intervals' }, !!range && section === 'intervals')
  const operations = useRecords({ ...base, section: 'operations', order: 'desc' }, !!range && section === 'operations')
  const chosen = scoped ? undefined : evidenceTarget
  const evidence = useRecords(
    {
      ...base,
      section: 'evidence',
      order: 'desc',
      ...targetFilter(chosen),
    },
    !!range && (scoped || !!chosen) && section === 'evidence',
  )
  const carried = useRecords({ ...base, section: 'events' }, !!range && section === 'operations', true)
  const audit = useRecords({ ...base, section: 'audit' }, !!range && section === 'audit')
  const legacy = useRecords(
    { ...base, section: 'legacyConflicts' },
    !!range && section === 'intervals' && !!intervals.view?.counts.legacyConflicts,
  )
  const active = { intervals, operations, evidence, audit }[section]

  const availableInterval =
    detail &&
    intervals.view?.intervals.some(
      item =>
        item.partId === detail.interval.partId &&
        item.gearId === detail.interval.gearId &&
        item.position === detail.interval.position &&
        compareChangeInstants(item.start, detail.interval.start) === 0,
    )
  const detailRecords = useRecords(intervalQuery(detail, range), section === 'intervals' && !!availableInterval)
  const correctionScope = { ...scope, ...targetFilter(scoped ? editor?.operation.editTarget : undefined) }
  const correction = useCorrectionRecords(correctionScope, scoped ? { ...range, position } : undefined, !!editor)

  const operationsShown = pin(operations.view?.operations, section === 'operations' ? focusedEffective : undefined)
  const auditShown = pin(audit.view?.audit, section === 'audit' ? (focusedAudit ?? focusedEffective) : undefined)
  // Parts and equipment no longer in the selection, such as a stored or retired part, are named from the inventory.
  const exchanges = {
    ...effectiveLookup.view?.exchanges,
    ...operations.view?.exchanges,
    ...auditLookup.view?.exchanges,
    ...audit.view?.exchanges,
  }
  const cancelled = { ...auditLookup.view?.cancelled, ...audit.view?.cancelled }
  const listed = section === 'operations' || section === 'audit'
  const shownTargets = [
    ...(listed ? Object.values(exchanges).flat() : []).flatMap(exchangeTargets),
    ...(section === 'operations'
      ? operationsShown.map(operationForEdit)
      : section === 'audit'
        ? [...auditShown, ...Object.values(cancelled)]
        : []
    ).flatMap(inventoryTargets),
    ...(section === 'intervals' ? (intervals.view?.intervals ?? []) : []).flatMap(item => [
      { kind: 'part' as const, id: item.partId },
      { kind: 'gear' as const, id: item.gearId },
      ...(item.recorded ? [holderOf(item.recorded)].filter(target => target !== undefined) : []),
    ]),
  ]
  const unnamed = shownTargets.some(target => target.kind !== 'account' && target.id && !lookup(rows, target))
  const inventory = useRecords({ view: 'inventory', mount: 'all' }, unnamed, true)
  const known = inventory.view?.items ?? []
  const targetLabel = (target: WorkshopTarget) => {
    const row = lookup(rows, target) ?? lookup(known, target)
    return row && nameOf(row)
  }
  const activityTitles = titlesOf(
    [active.view, detailRecords.view, correction.anchors, correction.context, effectiveLookup.view, auditLookup.view],
    [evidence.view?.evidence, detailRecords.view?.evidence, correction.anchors?.evidence],
  )
  const canonical = active.view ?? effectiveLookup.view ?? auditLookup.view
  const view: WorkshopView | undefined = active.view
  const findingFocus = lookupFocus && !focusedEffective && !focusedAudit
  const focusPending =
    (findingFocus || (lookupFocus && !focusedEffective && section === 'operations')) &&
    (effectiveLookup.pending || !!effectiveLookup.more || auditLookup.pending || !!auditLookup.more)
  const focusError = findingFocus && (effectiveLookup.failed || auditLookup.failed)
  const focusMissing = findingFocus && !focusPending && !focusError
  const relevantOperation = section === 'audit' ? (focusedAudit ?? focusedEffective) : focusedEffective
  const selectedHistory = section === 'audit' ? audit.view?.audit : operations.view?.operations
  const pinnedOutside =
    !!relevantOperation &&
    !!range &&
    !withinRange(relevantOperation.at, view?.range) &&
    !selectedHistory?.some(record => record.id === relevantOperation.id)

  function setSection(next: HistorySection) {
    setDetail(undefined)
    links.edit({ history: next, focus: null })
  }

  return (
    <div className="space-y-3">
      {/* The page itself names a past day above its tabs. */}
      {!showsReferenceDate(selection) && <ReferenceDate state={selection} zone={zone} />}
      {!selection.rangeValid && (
        <p role="status" className={mutedClass}>
          {t('workshop.range.invalidRange')}
        </p>
      )}
      {!selection.asOfValid && (
        <p role="status" className={mutedClass}>
          {t('workshop.range.invalidSnapshot')}
        </p>
      )}
      {!valid && range && (
        <p role="status" className={mutedClass}>
          {t('workshop.history.route.previousSelection')}
        </p>
      )}
      {focusPending && !focusError && (
        <p role="status" className={mutedClass}>
          {t('workshop.history.route.finding')}
        </p>
      )}
      {focusError && (
        <LoadFailed
          onRetry={() => {
            if (effectiveLookup.failed) void effectiveLookup.retry()
            if (auditLookup.failed) void auditLookup.retry()
          }}
        />
      )}
      {focusMissing && (
        <p role="status" className={mutedClass}>
          {t('workshop.history.route.missing')}
        </p>
      )}
      {pinnedOutside && (
        <p role="status" className={mutedClass}>
          {t('workshop.history.route.outsideRange')}
        </p>
      )}
      <WorkshopHistory
        rows={uniqueRows(known, rows)}
        snapshot={range?.asOf}
        positionLabel={positionLabel}
        zone={canonical?.zone ?? zone}
        view={{
          ...canonical,
          intervalTotals: detailRecords.view?.intervalTotals,
          exchanges,
          batches: { ...effectiveLookup.view?.batches, ...operations.view?.batches },
          cancelled,
          priorIdentities: {
            ...effectiveLookup.view?.priorIdentities,
            ...operations.view?.priorIdentities,
            ...auditLookup.view?.priorIdentities,
            ...audit.view?.priorIdentities,
          },
        }}
        historicalTarget={partId ? { kind: 'part', id: partId } : gearId ? { kind: 'gear', id: gearId } : undefined}
        section={section}
        onSectionChange={setSection}
        operations={operationsShown}
        {...correction.dialog}
        anchorIssues={active.view?.anchorIssues ?? effectiveLookup.view?.anchorIssues ?? auditLookup.view?.anchorIssues}
        correctionAnchorIssues={correction.context?.anchorIssues}
        audit={auditShown}
        intervals={intervals.view?.intervals}
        evidence={section === 'intervals' ? (detailRecords.view?.evidence ?? []) : evidence.view?.evidence}
        legacyConflicts={legacy.view?.legacyConflicts}
        legacyServices={carried.view?.events?.filter(event => event.legacy && !event.operationId)}
        focusId={focusedId}
        onAuditFocus={id => links.edit({ history: 'audit', focus: id })}
        onOperationFocus={id => links.edit({ history: 'operations', focus: id })}
        onEditingChange={setEditor}
        onTargetSelect={links.openTarget}
        onLegacyConflict={conflict => {
          const { target } = conflict
          const row = lookup(rows, target)
          const gear = target.kind === 'gear' ? target.id : (row?.today.gearId ?? row?.at.gearId)
          const open = legacyPointLink(conflict, gear, links.reviewLinks)
          if (open) open()
          else links.navigate(links.url(undefined, { tab: 'review', component: null }))
        }}
        targetLabel={targetLabel}
        activityLabel={id => activityTitles.get(id)}
        receipts={[...(active.view?.receipts ?? []), ...(correction.context?.receipts ?? [])]}
        measurementSeries={{
          ...auditLookup.view?.measurementSeries,
          ...effectiveLookup.view?.measurementSeries,
          ...correction.context?.measurementSeries,
          ...active.view?.measurementSeries,
        }}
        onActivitySelect={links.reviewLinks.onActivity}
        onSnapshot={selection.setAsOf}
        onRetroactive={onRetroactive}
        onIntervalSelect={setDetail}
        onIntervalClose={() => setDetail(undefined)}
        onServiceCosts={operation => {
          const { kind, id } = editTargetOf(operation)
          if (kind === 'account') links.edit({ tab: 'costs', focus: null })
          else
            links.navigate(
              links.url(kind === 'gear' ? id : undefined, {
                tab: 'costs',
                component: kind === 'part' ? id : null,
                focus: null,
              }),
            )
        }}
        renderPostingCorrection={context => (
          <PostingCorrection
            {...context}
            rows={rows}
            zone={canonical?.zone ?? zone}
            activities={correction.dialog.activities}
            operations={correction.dialog.orderOperations}
          />
        )}
        onReview={(changes, done, revision) =>
          start(
            changes,
            done,
            revision ?? (editor ? (correction.context?.revision ?? canonical?.revision) : canonical?.revision),
          )
        }
        hasMore={{
          intervals: !!intervals.more && !intervals.failed,
          operations: !!operations.more && !operations.failed,
          evidence:
            section === 'intervals'
              ? !!detailRecords.more && !detailRecords.failed
              : !!evidence.more && !evidence.failed,
          audit: !!audit.more && !audit.failed,
        }}
        loadingMore={{
          intervals: pageLoading(intervals),
          operations: pageLoading(operations),
          evidence: section === 'intervals' ? pageLoading(detailRecords) : pageLoading(evidence),
          audit: pageLoading(audit),
        }}
        onLoadMore={collection => {
          if (collection === 'evidence' && section === 'intervals') detailRecords.load()
          else ({ intervals, operations, evidence, audit })[collection].load()
        }}
        sectionLead={
          section === 'evidence' &&
          !scoped && <EvidenceTarget rows={rows} value={evidenceTarget} onChange={setEvidenceTarget} />
        }
        sectionPlaceholder={
          !range || (section === 'evidence' && !scoped && !chosen) ? (
            <></>
          ) : !active.view ? (
            <ReadState rows={6} pending={active.pending} failed={active.failed} onRetry={active.retry} />
          ) : (
            // The operations list waits for the maintenance taken over, so it does not flash empty first.
            section === 'operations' && !carried.view && carried.pending && <Loading />
          )
        }
        sectionState={
          ((active.view && active.failed) || (section === 'operations' && carried.failed)) && (
            <LoadFailed
              onRetry={() => {
                if (active.failed) void active.retry()
                if (carried.failed) void carried.retry()
              }}
            />
          )
        }
        detailState={
          !detailRecords.view &&
          (detailRecords.pending || detailRecords.failed) && (
            <ReadState pending={detailRecords.pending} failed={detailRecords.failed} onRetry={detailRecords.retry} />
          )
        }
        detailAfter={detailRecords.view && detailRecords.failed && <LoadFailed onRetry={detailRecords.retry} />}
        renderTimeline={
          intervals.view
            ? ({ intervals: shown, selected, onSelect, renderList }) => (
                <>
                  {/* Without any interval the list below says so once; an empty chart would repeat it. */}
                  {shown.length > 0 && (
                    <Timeline
                      query={base}
                      view={intervals.view}
                      equipmentNames={
                        new Map(
                          [...known, ...rows]
                            .filter(row => row.target.kind === 'gear')
                            .map(row => [row.target.id, nameOf(row)]),
                        )
                      }
                      partNames={
                        new Map(
                          [...known, ...rows]
                            .filter(row => row.target.kind === 'part')
                            .map(row => [row.target.id, nameOf(row)]),
                        )
                      }
                      positionLabel={positionLabel}
                      groupOf={intervalGroups(rows, schema, language, t)}
                      onSelect={links.reviewLinks.onPart}
                      selection={{ selected, onSelect }}
                      renderList={renderList}
                    />
                  )}
                  {legacy.pending && <Loading />}
                  {legacy.failed && <LoadFailed onRetry={legacy.retry} />}
                  {legacy.more && !legacy.failed && (
                    <button
                      className={secondaryClass}
                      type="button"
                      disabled={pageLoading(legacy)}
                      onClick={legacy.load}
                    >
                      {t('workshop.history.route.moreConflicts')}
                    </button>
                  )}
                </>
              )
            : undefined
        }
      />
    </div>
  )
}

function targetFilter(target?: WorkshopTarget) {
  if (!target) return {}
  return {
    gear: target.kind === 'gear' ? target.id : undefined,
    part: target.kind === 'part' ? target.id : undefined,
  }
}

function inventoryTargets(operation: WorkshopOperation) {
  const targets = operationTargets(operation)
  if (!operation.origin || !operation.evidenceOnly) return targets
  return targets.filter(target => targetKey(target) !== targetKey(operation.target))
}

function exchangeTargets({ gearId, parentId, removedPartId, mountedPartId }: WorkshopExchange): WorkshopTarget[] {
  const parts = [parentId, removedPartId, mountedPartId].filter(id => id !== undefined)
  return [...parts.map(id => ({ kind: 'part', id })), ...(gearId ? [{ kind: 'gear', id: gearId }] : [])]
}

/** Activities belong to one piece of equipment or part, so the account's history asks which. */
function EvidenceTarget({
  rows,
  value,
  onChange,
}: {
  rows: readonly WorkshopRow[]
  value?: WorkshopTarget
  onChange: (target?: WorkshopTarget) => void
}) {
  const { t, i18n } = useTranslation()
  const choices = (kind: string) =>
    rows
      .filter(row => row.target.kind === kind)
      .sort((a, b) => nameOf(a).localeCompare(nameOf(b), i18n.language))
      .map(row => (
        <option key={targetKey(row.target)} value={targetKey(row.target)}>
          {nameOf(row)}
        </option>
      ))
  return (
    <label className={`${fieldClass} max-w-md`}>
      {t('workshop.history.activity.choose')}
      <select
        className={inputClass}
        value={value ? targetKey(value) : ''}
        onChange={event => onChange(rows.find(row => targetKey(row.target) === event.target.value)?.target)}
      >
        <option value="">{t('workshop.history.activity.choosePlaceholder')}</option>
        <optgroup label={t('navigation.gear')}>{choices('gear')}</optgroup>
        <optgroup label={t('workshop.parts.title')}>{choices('part')}</optgroup>
      </select>
    </label>
  )
}

export function intervalQuery(detail?: HistoryIntervalContext, range?: Range): WorkshopQuery {
  const interval = detail?.interval
  return {
    view: 'part',
    part: interval?.partId,
    gear: interval?.gearId,
    mount: 'period',
    section: 'evidence',
    order: 'desc',
    position: interval?.position,
    interval: interval?.start,
    from: detail?.whole ? undefined : range?.from,
    through: detail?.whole ? undefined : range?.through,
  }
}

function operationId(value: string | null) {
  return value && /^[a-f\d]{8}(?:-[a-f\d]{4}){3}-[a-f\d]{12}$/i.test(value) ? value : undefined
}

function withinRange(at: string, range?: WorkshopView['range']) {
  return (
    !range ||
    ((!range.start || compareChangeInstants(at, range.start) >= 0) &&
      (!range.end || compareChangeInstants(at, range.end) < 0))
  )
}

/** Activity titles the loaded views name: anchors and reviews of operations, and evidence rows. */
function titlesOf(
  views: readonly (WorkshopView | undefined)[],
  evidence: readonly (readonly WorkshopEvidence[] | undefined)[],
) {
  const titles = new Map<string, string>()
  for (const view of views) for (const [id, title] of Object.entries(view?.activityTitles ?? {})) titles.set(id, title)
  for (const rows of evidence)
    for (const row of rows ?? []) if (row.activityTitle) titles.set(row.activityId, row.activityTitle)
  return titles
}

function pin(records: readonly WorkshopOperation[] | null | undefined, focused?: WorkshopOperation) {
  const entries = records ?? []
  return focused && !entries.some(operation => operation.id === focused.id) ? [...entries, focused] : entries
}

function useFindRecord(records: Records, searching: boolean) {
  const { more, pending, failed, load } = records
  useEffect(() => {
    if (searching && more && !pending && !failed) load()
  }, [searching, more, pending, failed, load])
}

function pageLoading(records: Records) {
  return 'loadingMore' in records && records.loadingMore === true
}
