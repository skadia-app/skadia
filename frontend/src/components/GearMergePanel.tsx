import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { GearMergeRuleRef } from '@/api/gearMerge'
import type { Gear } from '@/api/types'
import type { WorkshopTarget } from '@/api/workshop'
import { DirectMergeDialog, RuleList } from '@/components/gear/merge/DirectMergeDialog'
import type { MergeNames } from '@/components/gear/merge/MergeComparison'
import { useGearDuplicates } from '@/components/gear/merge/useGearDuplicates'
import { useDuplicateNameDetails } from '@/components/gear/workshop/equipmentNames'
import { mutedClass, secondaryClass } from '@/components/gear/workshop/controls'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

type Merged = MergeNames & { target: WorkshopTarget; revokedRules?: readonly GearMergeRuleRef[] }

const sameTarget = (a: WorkshopTarget, b: WorkshopTarget) => a.kind === b.kind && a.id === b.id

export interface GearMergePanelProps {
  onClose: () => void
}

/** Finds equipment recorded twice and leads to the merge of two entries. */
export default function GearMergePanel({ onClose }: GearMergePanelProps) {
  const { t } = useTranslation()
  const [comparing, setComparing] = useState<Merged & { sourceId: string }>()
  const [merged, setMerged] = useState<Merged>()

  const { suggestions, gear, pairs } = useGearDuplicates()
  const details = useDuplicateNameDetails(gear.data ?? [], gear.data ?? [])
  const label = (item: Gear) => {
    const detail = details.get(item.id)
    return detail ? `${item.name} (${detail})` : item.name
  }

  const queries = [suggestions, gear]
  const failed = queries.filter(query => query.isError)
  const items = (gear.data ?? []).map(item => ({
    target: { kind: 'gear', id: item.id } as const,
    name: label(item),
  }))

  function compare(source: WorkshopTarget, primary: WorkshopTarget) {
    const name = (target: WorkshopTarget) => items.find(item => sameTarget(item.target, target))?.name ?? ''
    const names = { source: name(source), primary: name(primary), target: primary }
    setMerged(undefined)
    setComparing({ ...names, sourceId: source.id })
  }

  return (
    <div className="space-y-4">
      {merged && (
        <div
          role="status"
          className="rounded-lg border border-emerald-200 bg-emerald-50 px-3 py-2 text-sm text-emerald-800 dark:border-emerald-800 dark:bg-emerald-950/30 dark:text-emerald-200"
        >
          <p>{t('gearPages.merge.done', { source: merged.source, primary: merged.primary })}</p>
          <Link to={`/gear/${encodeURIComponent(merged.target.id)}`} className="font-medium underline">
            {t('gearPages.merge.open', { name: merged.primary })}
          </Link>
          {!!merged.revokedRules?.length && (
            <div className="mt-2">
              {t('gearPages.merge.revokedDelivery', { count: merged.revokedRules.length })}
              <RuleList rules={merged.revokedRules} />
            </div>
          )}
        </div>
      )}
      {failed.length > 0 ? (
        <div role="alert" className="flex flex-wrap items-center gap-3 text-sm text-rose-700 dark:text-rose-300">
          <p>{t('gearPages.merge.searchFailed')}</p>
          <button
            type="button"
            className={secondaryClass}
            onClick={() => failed.forEach(query => void query.refetch())}
          >
            {t('common.retry')}
          </button>
        </div>
      ) : queries.some(query => query.isPending) ? (
        <p role="status" className={mutedClass}>
          {t('gearPages.merge.searching')}
        </p>
      ) : (
        <p className={mutedClass}>
          {pairs.length ? t('gearPages.merge.found', { count: pairs.length }) : t('gearPages.merge.noneFound')}
        </p>
      )}
      {failed.length === 0 && pairs.length > 0 && (
        <ul className="divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
          {pairs.map(pair => (
            <li key={pair.map(item => item.id).join(':')} className="py-3">
              <SuggestedPair pair={pair} label={label} onCompare={compare} />
            </li>
          ))}
        </ul>
      )}
      <button type="button" className={secondaryClass} onClick={onClose}>
        {t('common.close')}
      </button>
      {comparing && (
        <DirectMergeDialog
          sourceId={comparing.sourceId}
          primaryId={comparing.target.id}
          onClose={() => setComparing(undefined)}
          onMerged={revokedRules => {
            setComparing(undefined)
            setMerged({ ...comparing, revokedRules })
          }}
        />
      )}
    </div>
  )
}

/** One suggestion: the user picks the entry that remains before seeing the consequences. */
function SuggestedPair({
  pair,
  label,
  onCompare,
}: {
  pair: readonly [Gear, Gear]
  label: (item: Gear) => string
  onCompare: (source: WorkshopTarget, primary: WorkshopTarget) => void
}) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const [a, b] = pair
  // The entry with more activities is usually the established one.
  const [primaryId, setPrimary] = useState((b.total_activities ?? 0) > (a.total_activities ?? 0) ? b.id : a.id)
  const sourceId = primaryId === a.id ? b.id : a.id
  return (
    <fieldset className="grid gap-x-6 gap-y-3 md:grid-cols-[1fr_auto] md:items-center">
      <legend className="mb-1 text-sm font-medium">{t('gearPages.merge.which')}</legend>
      <div className="grid gap-2 sm:grid-cols-2">
        {pair.map(item => (
          <label key={item.id} className="flex min-w-0 cursor-pointer items-start gap-2 text-sm">
            <input
              type="radio"
              name={`merge-${a.id}-${b.id}`}
              className="mt-1 accent-accent-DEFAULT"
              checked={item.id === primaryId}
              onChange={() => setPrimary(item.id)}
            />
            <span className="min-w-0 wrap-anywhere">
              {label(item)}
              <span className={`block ${mutedClass}`}>
                {[
                  [item.brand, item.model].filter(Boolean).join(' '),
                  formatDistanceCompact(item.total_distance_m ?? 0),
                  t('gearPages.merge.moved.activities', { count: item.total_activities ?? 0 }),
                ]
                  .filter(Boolean)
                  .join(' · ')}
              </span>
            </span>
          </label>
        ))}
      </div>
      <div className="flex flex-wrap gap-2">
        <button
          type="button"
          className={secondaryClass}
          onClick={() => onCompare({ kind: 'gear', id: sourceId }, { kind: 'gear', id: primaryId })}
        >
          {t('gearPages.merge.compare')}
        </button>
      </div>
    </fieldset>
  )
}
