import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopQuery, WorkshopRow, WorkshopTarget } from '@/api/workshop'
import { fieldClass, inputClass } from '../controls'
import { nameOf, targetKey } from '../rows'
import { LoadFailed, Loading, ReadState } from '../readState'
import type { useWorkshopSelection } from '../selection'
import { useRecords } from '../useRecords'
import { sameInterval } from './historyModel'
import type { HistoryIntervalContext, HistorySection, WorkshopHistoryProps } from './types'

export type HistoryRange = Pick<WorkshopQuery, 'from' | 'through' | 'asOf' | 'activity'>

export function useHistoryRange(selection: ReturnType<typeof useWorkshopSelection>) {
  const [lastValid, setLastValid] = useState<HistoryRange>()
  const { from, through, asOf, activity } = selection.range
  const valid = selection.rangeValid && selection.asOfValid
  useEffect(() => {
    if (valid) setLastValid({ from, through, asOf, activity })
  }, [valid, from, through, asOf, activity])

  const range = valid ? selection.range : lastValid
  return { range, valid }
}

export function useHistorySections(
  scope: Pick<WorkshopQuery, 'view' | 'gear' | 'part' | 'mount'>,
  range: HistoryRange | undefined,
  position: string | undefined,
  section: HistorySection,
  rows: readonly WorkshopRow[],
) {
  const [detail, setDetail] = useState<HistoryIntervalContext>()
  const [evidenceTarget, setEvidenceTarget] = useState<WorkshopTarget>()
  const scoped = Boolean(scope.gear || scope.part)
  const base = { ...scope, ...range, position }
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

  const availableInterval = detail && intervals.view?.intervals.some(item => sameInterval(item, detail.interval))
  const detailRecords = useRecords(intervalQuery(detail, range), section === 'intervals' && !!availableInterval)
  const pagination = { intervals, operations, evidence: section === 'intervals' ? detailRecords : evidence, audit }
  const presentation: Pick<
    WorkshopHistoryProps,
    | 'hasMore'
    | 'loadingMore'
    | 'onLoadMore'
    | 'sectionLead'
    | 'sectionPlaceholder'
    | 'sectionState'
    | 'detailState'
    | 'detailAfter'
  > = {
    hasMore: Object.fromEntries(
      Object.entries(pagination).map(([name, records]) => [name, !!records.more && !records.failed]),
    ),
    loadingMore: Object.fromEntries(Object.entries(pagination).map(([name, records]) => [name, pageLoading(records)])),
    onLoadMore: collection => pagination[collection].load(),
    sectionLead: section === 'evidence' && !scoped && (
      <EvidenceTarget rows={rows} value={evidenceTarget} onChange={setEvidenceTarget} />
    ),
    sectionPlaceholder:
      !range || (section === 'evidence' && !scoped && !chosen) ? (
        <></>
      ) : !active.view ? (
        <ReadState rows={6} pending={active.pending} failed={active.failed} onRetry={active.retry} />
      ) : (
        // Do not flash an empty list while taken-over maintenance is still loading.
        section === 'operations' && !carried.view && carried.pending && <Loading />
      ),
    sectionState: ((active.view && active.failed) || (section === 'operations' && carried.failed)) && (
      <LoadFailed
        onRetry={() => {
          if (active.failed) void active.retry()
          if (carried.failed) void carried.retry()
        }}
      />
    ),
    detailState: !detailRecords.view && (detailRecords.pending || detailRecords.failed) && (
      <ReadState pending={detailRecords.pending} failed={detailRecords.failed} onRetry={detailRecords.retry} />
    ),
    detailAfter: detailRecords.view && detailRecords.failed && <LoadFailed onRetry={detailRecords.retry} />,
  }
  return {
    base,
    active,
    intervals,
    operations,
    evidence,
    carried,
    audit,
    legacy,
    detailRecords,
    setDetail,
    presentation,
  }
}

export function targetFilter(target?: WorkshopTarget) {
  if (!target) return {}
  return {
    gear: target.kind === 'gear' ? target.id : undefined,
    part: target.kind === 'part' ? target.id : undefined,
  }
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

export function intervalQuery(detail?: HistoryIntervalContext, range?: HistoryRange): WorkshopQuery {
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

export function pageLoading(records: ReturnType<typeof useRecords>) {
  return 'loadingMore' in records && records.loadingMore === true
}
