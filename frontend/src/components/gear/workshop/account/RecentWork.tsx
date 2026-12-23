import { CheckCircle2, ChevronRight } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { WorkshopRow, ServiceEvent } from '@/api/workshop'
import { formatChangeInstant } from '../dates'
import { mutedClass } from '../controls'
import { lookup } from '../rows'
import { LoadFailed, Loading } from '../readState'
import { workTitle } from '../maintenance/workTitle'
import { useCareRow } from '../useCareRow'

export interface RecentWorkProps {
  /** The newest service entries first, as the server lists the events section. */
  events?: readonly ServiceEvent[]
  zone: string
  pending?: boolean
  failed?: boolean
  onRetry?: () => unknown
  /** Equipment of the account, to name where a serviced part is mounted. */
  equipment: readonly WorkshopRow[]
  onOpen: (event: ServiceEvent) => void
}

/** The latest maintenance work across the account: what was done, on which part and equipment, and when. */
export function RecentWork({ events, zone, pending, failed, onRetry, equipment, onOpen }: RecentWorkProps) {
  const { t } = useTranslation()
  if (failed) return <LoadFailed onRetry={onRetry} className="px-4 py-3" />
  if (pending || !events) return <Loading text={t('workshop.care.loading.log')} rows={3} className="px-4 py-3" />
  if (!events.length) return <p className={`px-4 py-3 ${mutedClass}`}>{t('workshop.home.noWork')}</p>
  return (
    <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">
      {events.map(event => (
        <RecentEntry key={event.id} event={event} zone={zone} equipment={equipment} onOpen={onOpen} />
      ))}
    </ul>
  )
}

function RecentEntry({
  event,
  zone,
  equipment,
  onOpen,
}: { event: ServiceEvent } & Pick<RecentWorkProps, 'zone' | 'equipment' | 'onOpen'>) {
  const { t, i18n } = useTranslation()
  const part = event.target.kind === 'part'
  // The serviced part or equipment, for its name, its task names and where it is mounted.
  const read = useCareRow(event.target)
  const { row } = read
  const gearId = part ? row?.today?.gearId : event.target.id
  const gear = gearId ? (lookup(equipment, { kind: 'gear', id: gearId })?.name ?? read.gear?.name) : undefined
  const { title } = workTitle(event, row, i18n.language, t)
  // The names of the tasks are still on their way; a stand-in text would only be replaced by them.
  const unnamed = read.pending && !event.description && !event.work
  const where = part ? [row?.name, gear ?? (row && t('workshop.home.inStock'))] : [row?.name ?? gear]
  const subtitle = where.filter(Boolean).join(' · ')
  return (
    <li>
      <button
        type="button"
        className="flex w-full min-w-0 cursor-pointer items-start gap-3 px-4 py-2.5 text-start hover:bg-neutral-50 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT dark:hover:bg-neutral-900"
        onClick={() => onOpen(event)}
      >
        <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
        <span className="min-w-0 flex-1">
          <span className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-3">
            <span className="min-w-0 text-sm font-medium wrap-anywhere">
              {unnamed ? (
                <span
                  role="status"
                  aria-label={t('workshop.parts.loading')}
                  className="inline-block h-3.5 w-32 rounded bg-neutral-200 dark:bg-neutral-800"
                />
              ) : (
                title
              )}
            </span>
            <time dateTime={event.at} className="shrink-0 text-xs text-neutral-600 dark:text-neutral-400">
              {formatChangeInstant(event.at, i18n.language, zone)}
            </time>
          </span>
          {subtitle && (
            <span className="block text-xs text-neutral-600 wrap-anywhere dark:text-neutral-400">{subtitle}</span>
          )}
        </span>
        <ChevronRight className="mt-0.5 size-4 shrink-0 text-neutral-400" aria-hidden="true" />
      </button>
    </li>
  )
}
