import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopQuery, WorkshopRow } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useAuthSessionRevision } from '@/lib/authSession'
import { useGearSchema } from '@/lib/gearSchema'
import { useCurrentUserId } from '@/providers/UserProvider'
import { mutedClass } from '../controls'
import { positionLabels } from '../positionLabels'
import { editTargetOf } from '../operationEdit'
import { legacyPointLink } from '../review/legacyPoints'
import { lookup, uniqueRows } from '../rows'
import type { useWorkshopSelection } from '../selection'
import type { StartReview } from '../WorkshopConfirmation'
import type { useWorkshopLinks } from '../workshopLinks'
import { ReferenceDate, showsReferenceDate } from '../WorkshopRange'
import { HistoryTimeline } from './HistoryTimeline'
import { titlesOf, useHistoryLabels } from './historyLabels'
import { PostingCorrection } from './PostingCorrection'
import type { HistorySection, RetroactiveContext, HistoryEdit } from './types'
import { useCorrectionRecords } from './useCorrectionRecords'
import { HistoryFocusState, pin, useHistoryFocus } from './useHistoryFocus'
import { targetFilter, useHistoryRange, useHistorySections } from './useHistorySections'
import { WorkshopHistory } from './WorkshopHistory'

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

export function HistoryPanel(props: HistoryPanelProps) {
  const user = useCurrentUserId()
  const session = useAuthSessionRevision()
  return <ScopedHistory key={JSON.stringify([user, session, props.gearId, props.partId])} {...props} />
}

function ScopedHistory({ gearId, partId, rows, selection, links, zone, start, onRetroactive }: HistoryPanelProps) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const [editor, setEditor] = useState<HistoryEdit | null>(null)
  const { range, valid } = useHistoryRange(selection)
  const language = supportedLanguageFrom(i18n.language)
  const positionLabel = positionLabels(rows, schema, language)
  const scoped = Boolean(gearId || partId)
  const scope: WorkshopQuery = { view: 'history', gear: gearId, part: partId, mount: 'period' }
  const position = links.search.get('position') || undefined
  const focus = useHistoryFocus(scope, !!range, links.search)
  const { section, effectiveLookup, auditLookup } = focus
  const records = useHistorySections(scope, range, position, section, rows)
  const { base, active, intervals, operations, evidence, carried, audit, legacy, detailRecords, setDetail } = records
  const correctionScope = { ...scope, ...targetFilter(scoped ? editor?.operation.editTarget : undefined) }
  const correction = useCorrectionRecords(correctionScope, scoped ? { ...range, position } : undefined, !!editor)

  const operationsShown = pin(operations.view?.operations, section === 'operations' ? focus.effective : undefined)
  const auditShown = pin(audit.view?.audit, section === 'audit' ? (focus.audit ?? focus.effective) : undefined)
  const exchanges = {
    ...effectiveLookup.view?.exchanges,
    ...operations.view?.exchanges,
    ...auditLookup.view?.exchanges,
    ...audit.view?.exchanges,
  }
  const cancelled = { ...auditLookup.view?.cancelled, ...audit.view?.cancelled }
  const { known, targetLabel } = useHistoryLabels({
    rows,
    section,
    operations: operationsShown,
    audit: auditShown,
    intervals: intervals.view?.intervals,
    exchanges,
    cancelled,
  })
  const activityTitles = titlesOf(
    [active.view, detailRecords.view, correction.anchors, correction.context, effectiveLookup.view, auditLookup.view],
    [evidence.view?.evidence, detailRecords.view?.evidence, correction.anchors?.evidence],
  )
  const canonical = active.view ?? effectiveLookup.view ?? auditLookup.view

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
      <HistoryFocusState
        focus={focus}
        selected={active.view}
        entries={section === 'audit' ? audit.view?.audit : operations.view?.operations}
        hasRange={!!range}
      />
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
        focusId={focus.id}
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
        {...records.presentation}
        renderTimeline={
          intervals.view
            ? ({ intervals: shown, selected, onSelect, renderList }) => (
                <HistoryTimeline
                  query={base}
                  view={intervals.view}
                  schema={schema}
                  rows={rows}
                  known={known}
                  legacy={legacy}
                  positionLabel={positionLabel}
                  onSelect={links.reviewLinks.onPart}
                  selection={{ selected, onSelect }}
                  renderList={renderList}
                  shown={shown}
                />
              )
            : undefined
        }
      />
    </div>
  )
}
