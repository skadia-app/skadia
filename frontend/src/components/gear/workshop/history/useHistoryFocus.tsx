import { useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopOperation, WorkshopQuery, WorkshopView } from '@/api/workshop'
import { compareChangeInstants } from '../changeTimeValue'
import { mutedClass } from '../controls'
import { LoadFailed } from '../readState'
import { useRecords } from '../useRecords'
import type { HistorySection } from './types'

const sections: HistorySection[] = ['intervals', 'operations', 'evidence', 'audit']

export function useHistoryFocus(
  scope: Pick<WorkshopQuery, 'view' | 'gear' | 'part' | 'mount'>,
  enabled: boolean,
  search: URLSearchParams,
) {
  const id = operationId(search.get('focus'))
  const requested = sections.find(item => item === search.get('history'))
  const defaultSection = requested ?? (id ? 'operations' : 'intervals')
  const searching = !!id && enabled
  const effectiveLookup = useRecords({ ...scope, section: 'operations' }, searching)
  const effective = effectiveLookup.view?.operations.find(operation => operation.id === id)
  const auditLookup = useRecords({ ...scope, section: 'audit' }, searching && !effective)
  const audit = auditLookup.view?.audit?.find(operation => operation.id === id)
  const effectiveComplete = effectiveLookup.failed || (!effectiveLookup.more && !!effectiveLookup.view)
  const section = defaultSection === 'operations' && audit && !effective && effectiveComplete ? 'audit' : defaultSection

  // Search all pages without widening the displayed date selection.
  useFindRecord(effectiveLookup, searching && !effective)
  useFindRecord(auditLookup, searching && !effective && !audit)
  const finding = searching && !effective && !audit
  const pending =
    (finding || (searching && !effective && section === 'operations')) &&
    (effectiveLookup.pending || !!effectiveLookup.more || auditLookup.pending || !!auditLookup.more)
  const failed = finding && (effectiveLookup.failed || auditLookup.failed)
  const missing = finding && !pending && !failed

  function retry() {
    if (effectiveLookup.failed) void effectiveLookup.retry()
    if (auditLookup.failed) void auditLookup.retry()
  }

  return { id, section, effective, audit, effectiveLookup, auditLookup, pending, failed, missing, retry }
}

export function HistoryFocusState({
  focus,
  selected,
  entries,
  hasRange,
}: {
  focus: ReturnType<typeof useHistoryFocus>
  selected?: WorkshopView
  entries?: readonly WorkshopOperation[] | null
  hasRange: boolean
}) {
  const { t } = useTranslation()
  const operation = focus.section === 'audit' ? (focus.audit ?? focus.effective) : focus.effective
  const outside =
    operation &&
    hasRange &&
    !withinRange(operation.at, selected?.range) &&
    !entries?.some(item => item.id === operation.id)
  return (
    <>
      {focus.pending && !focus.failed && (
        <p role="status" className={mutedClass}>
          {t('workshop.history.route.finding')}
        </p>
      )}
      {focus.failed && <LoadFailed onRetry={focus.retry} />}
      {focus.missing && (
        <p role="status" className={mutedClass}>
          {t('workshop.history.route.missing')}
        </p>
      )}
      {outside && (
        <p role="status" className={mutedClass}>
          {t('workshop.history.route.outsideRange')}
        </p>
      )}
    </>
  )
}

export function pin(records: readonly WorkshopOperation[] | null | undefined, focused?: WorkshopOperation) {
  const entries = records ?? []
  return focused && !entries.some(operation => operation.id === focused.id) ? [...entries, focused] : entries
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

function useFindRecord(records: ReturnType<typeof useRecords>, searching: boolean) {
  const { more, pending, failed, load } = records
  useEffect(() => {
    if (searching && more && !pending && !failed) load()
  }, [searching, more, pending, failed, load])
}
