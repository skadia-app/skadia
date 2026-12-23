import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopQuery, WorkshopRow, WorkshopView } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useAuthSessionRevision } from '@/lib/authSession'
import { useGearSchema } from '@/lib/gearSchema'
import { useCurrentUserId } from '@/providers/UserProvider'
import { mutedClass, secondaryClass } from '../controls'
import { Timeline } from '../Timeline'
import type { useWorkshopSelection } from '../selection'
import { ReferenceDate, showsReferenceDate } from '../WorkshopRange'
import { useRecords } from '../useRecords'
import { lookup, nameOf } from '../rows'
import type { useWorkshopLinks } from '../workshopLinks'
import type { StartReview } from '../WorkshopConfirmation'
import type { HistorySection, RetroactiveContext, HistoryEdit } from './types'
import { intervalGroups } from './historyGroups'
import { positionLabels } from '../positionLabels'
import { legacyPointLink } from '../review/legacyPoints'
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
  const [editor, setEditor] = useState<HistoryEdit | null>(null)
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
  const requested = sections.find(item => item === links.search.get('history'))
  const base = { ...scope, ...range, position }
  const section = requested ?? 'intervals'
  const intervals = useRecords({ ...base, section: 'intervals' }, !!range && section === 'intervals')
  const operations = useRecords({ ...base, section: 'operations', order: 'desc' }, !!range && section === 'operations')
  const evidence = useRecords(
    {
      ...base,
      section: 'evidence',
      order: 'desc',
    },
    !!range && section === 'evidence',
  )
  const carried = useRecords({ ...base, section: 'events' }, !!range && section === 'operations', true)
  const audit = useRecords({ ...base, section: 'audit' }, !!range && section === 'audit')
  const legacy = useRecords(
    { ...base, section: 'legacyConflicts' },
    !!range && section === 'intervals' && !!intervals.view?.counts.legacyConflicts,
  )
  const active = { intervals, operations, evidence, audit }[section]

  const correction = useCorrectionRecords(scope, scoped ? { ...range, position } : undefined, !!editor)

  const view: WorkshopView | undefined = active.view
  function setSection(next: HistorySection) {
    links.edit({ history: next })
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
      <WorkshopHistory
        rows={rows}
        snapshot={range?.asOf}
        positionLabel={positionLabel}
        zone={view?.zone ?? zone}
        view={{
          ...view,
          exchanges: { ...operations.view?.exchanges, ...audit.view?.exchanges },
          batches: operations.view?.batches,
          cancelled: audit.view?.cancelled,
          priorIdentities: { ...operations.view?.priorIdentities, ...audit.view?.priorIdentities },
        }}
        historicalTarget={partId ? { kind: 'part', id: partId } : gearId ? { kind: 'gear', id: gearId } : undefined}
        section={section}
        onSectionChange={setSection}
        operations={operations.view?.operations}
        {...correction.dialog}
        audit={audit.view?.audit}
        intervals={intervals.view?.intervals}
        evidence={evidence.view?.evidence}
        legacyConflicts={legacy.view?.legacyConflicts}
        legacyServices={carried.view?.events?.filter(event => event.legacy && !event.operationId)}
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
        receipts={[...(active.view?.receipts ?? []), ...(correction.context?.receipts ?? [])]}
        measurementSeries={{
          ...correction.context?.measurementSeries,
          ...active.view?.measurementSeries,
        }}
        onActivitySelect={links.reviewLinks.onActivity}
        onSnapshot={selection.setAsOf}
        onRetroactive={onRetroactive}
        onServiceCosts={operation => {
          const { kind, id } = operation.target
          if (kind === 'account') links.edit({ tab: 'costs' })
          else
            links.navigate(
              links.url(kind === 'gear' ? id : undefined, {
                tab: 'costs',
                component: kind === 'part' ? id : null,
              }),
            )
        }}
        onReview={(changes, done) =>
          start(changes, done, editor ? (correction.context?.revision ?? view?.revision) : view?.revision)
        }
        hasMore={{
          intervals: !!intervals.more && !intervals.failed,
          operations: !!operations.more && !operations.failed,
          evidence: !!evidence.more && !evidence.failed,
          audit: !!audit.more && !audit.failed,
        }}
        loadingMore={{
          intervals: pageLoading(intervals),
          operations: pageLoading(operations),
          evidence: pageLoading(evidence),
          audit: pageLoading(audit),
        }}
        onLoadMore={collection => ({ intervals, operations, evidence, audit })[collection].load()}
        sectionPlaceholder={
          !range ? (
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
                        new Map(rows.filter(row => row.target.kind === 'gear').map(row => [row.target.id, nameOf(row)]))
                      }
                      partNames={
                        new Map(rows.filter(row => row.target.kind === 'part').map(row => [row.target.id, nameOf(row)]))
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

function pageLoading(records: Records) {
  return 'loadingMore' in records && records.loadingMore === true
}
