import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopTakeoverState } from '@/api/workshop'
import { changedTotals, LegacyTotalsTable } from './LegacyTotalsTable'

/**
 * What the automatic takeover added, changed and left open, with the complete comparison of the totals behind it.
 * `open` counts the cases still waiting in the review below, which shrink as they are settled.
 */
export function TakeoverReport({
  record,
  open,
  date,
  zone,
}: {
  record: NonNullable<WorkshopTakeoverState['reconciliation']>
  open: number
  date: (value: string) => string
  zone: string
}) {
  const { t } = useTranslation()
  const { fills, positions, costs, templates } = record
  const payers = (costs?.gearPayers ?? 0) + (costs?.stockPayers ?? 0)
  const additions = [
    !!costs?.currencyAmounts &&
      costs.currency &&
      t('workshop.review.takeover.completedCurrency', { count: costs.currencyAmounts, currency: costs.currency }),
    payers > 0 && t('workshop.review.takeover.completedPayers', { count: payers }),
    !!templates && t('workshop.review.takeover.templates', { count: templates }),
    !!positions?.placed && t('workshop.review.takeover.positionsPlaced', { count: positions.placed }),
    !!fills?.count && t('workshop.review.takeover.fills', { count: fills.count, inAssembly: fills.inAssembly }),
  ].filter(text => !!text)
  const changed = changedTotals(record.before, record.after)
  return (
    <details className="rounded-xl border border-neutral-200 p-4 text-sm dark:border-neutral-800">
      <summary className="cursor-pointer font-semibold">{t('workshop.review.takeover.impact')}</summary>
      <div className="mt-3 space-y-4">
        <div className="space-y-1 text-neutral-600 dark:text-neutral-400">
          <p>{t('workshop.review.takeover.automatic')}</p>
          <p>{t('workshop.review.takeover.reportAt', { date: date(record.at), zone })}</p>
        </div>
        <Part title={t('workshop.review.takeover.additions')}>
          {additions.length > 0 && (
            <ul className="list-disc space-y-1 ps-5">
              {additions.map(text => (
                <li key={text as string}>{text}</li>
              ))}
            </ul>
          )}
          {changed ? (
            <LegacyTotalsTable
              changedOnly
              before={record.before}
              after={record.after}
              explanations={record.explanations}
            />
          ) : (
            <p>{t('workshop.review.takeover.unchanged')}</p>
          )}
        </Part>
        <Part title={t('workshop.review.takeover.openTitle')}>
          <p>
            {open > 0
              ? t('workshop.review.takeover.openCases', { count: open })
              : record.conflicts > 0
                ? t('workshop.review.takeover.casesSettled', { count: record.conflicts })
                : t('workshop.review.takeover.noCases')}
          </p>
        </Part>
        <details>
          <summary className="cursor-pointer font-medium">{t('workshop.review.takeover.allTotals')}</summary>
          <div className="mt-2 space-y-2">
            {record.after.activityAssignments > 0 && (
              <p className="text-neutral-600 dark:text-neutral-400">{t('workshop.review.takeover.sharedActivities')}</p>
            )}
            <LegacyTotalsTable before={record.before} after={record.after} />
          </div>
        </details>
      </div>
    </details>
  )
}

function Part({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="space-y-2" aria-label={title}>
      <h3 className="font-medium">{title}</h3>
      {children}
    </section>
  )
}
