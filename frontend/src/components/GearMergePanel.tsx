import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { getDistinctGear, setGearDistinct, type GearMergeRuleRef } from '@/api/gearMerge'
import type { Gear } from '@/api/types'
import type { WorkshopTarget } from '@/api/workshop'
import { DirectMergeDialog, RuleList } from '@/components/gear/merge/DirectMergeDialog'
import type { MergeNames } from '@/components/gear/merge/MergeComparison'
import { type MergeItem, PairPicker } from '@/components/gear/merge/PairPicker'
import { useGearDuplicates } from '@/components/gear/merge/useGearDuplicates'
import { useDuplicateNameDetails } from '@/components/gear/workshop/equipmentNames'
import { linkClass, mutedClass, secondaryClass } from '@/components/gear/workshop/controls'
import { workshopLocation } from '@/components/gear/workshop/selection'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

type Merged = MergeNames & { target: WorkshopTarget; revokedRules?: readonly GearMergeRuleRef[] }

const sameTarget = (a: WorkshopTarget, b: WorkshopTarget) => a.kind === b.kind && a.id === b.id

export interface GearMergePanelProps {
  /** Closes the panel where it opens on demand; a page that always shows it leaves this out. */
  onClose?: () => void
  /** Accounts that keep their history in the workshop merge there, with its preview. */
  workshop?: {
    parts: readonly MergeItem[]
    merge: (source: WorkshopTarget, primary: WorkshopTarget, done: () => void) => void
  }
}

function itemHref({ kind, id }: WorkshopTarget) {
  return kind === 'gear'
    ? `/gear/${encodeURIComponent(id)}`
    : `/gear?${workshopLocation('', { tab: 'inventory', component: id })}`
}

/** Finds equipment recorded twice, remembers what is not, and leads to the merge of two entries. */
export default function GearMergePanel({ onClose, workshop }: GearMergePanelProps) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const [comparing, setComparing] = useState<Merged & { sourceId: string }>()
  const [merged, setMerged] = useState<Merged>()

  const { suggestions, gear, both, pairs } = useGearDuplicates()
  const distinct = useQuery({ queryKey: ['gear-distinct-pairs'], queryFn: getDistinctGear })
  const details = useDuplicateNameDetails(gear.data ?? [], gear.data ?? [])
  const label = (item: Gear) => {
    const detail = details.get(item.id)
    return detail ? `${item.name} (${detail})` : item.name
  }

  const separate = useMutation({
    mutationFn: ({ pair: [a, b], apart }: { pair: readonly [string, string]; apart: boolean }) =>
      setGearDistinct(a, b, apart),
    onSuccess: () =>
      Promise.all(
        ['gear-duplicate-candidates', 'gear-distinct-pairs'].map(key => client.invalidateQueries({ queryKey: [key] })),
      ),
  })

  const kept = (distinct.data ?? []).flatMap(pair => both(pair.gear_ids))
  const queries = [suggestions, distinct, gear]
  const failed = queries.filter(query => query.isError)
  const items: MergeItem[] = [
    ...(gear.data ?? [])
      .filter(item => !workshop || !item.review_status || ['none', 'confirmed'].includes(item.review_status))
      .map(item => ({
        target: { kind: 'gear', id: item.id } as const,
        typeKey: item.type,
        name: label(item),
      })),
    ...(workshop?.parts ?? []),
  ]

  function compare(source: WorkshopTarget, primary: WorkshopTarget) {
    const name = (target: WorkshopTarget) => items.find(item => sameTarget(item.target, target))?.name ?? ''
    const names = { source: name(source), primary: name(primary), target: primary }
    setMerged(undefined)
    if (workshop) workshop.merge(source, primary, () => setMerged(names))
    else setComparing({ ...names, sourceId: source.id })
  }

  return (
    <div className="space-y-4">
      {merged && (
        <div
          role="status"
          className="rounded-lg border border-emerald-200 bg-emerald-50 px-3 py-2 text-sm text-emerald-800 dark:border-emerald-800 dark:bg-emerald-950/30 dark:text-emerald-200"
        >
          <p>{t('gearPages.merge.done', { source: merged.source, primary: merged.primary })}</p>
          <Link to={itemHref(merged.target)} className="font-medium underline">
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
      {separate.isError && (
        <p role="alert" className="text-sm text-rose-700 dark:text-rose-300">
          {t('gearPages.merge.keepFailed')}
        </p>
      )}
      {failed.length === 0 && pairs.length > 0 && (
        <ul className="divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
          {pairs.map(pair => (
            <li key={pair.map(item => item.id).join(':')} className="py-3">
              <SuggestedPair
                pair={pair}
                label={label}
                disabled={separate.isPending}
                onCompare={compare}
                onKeepBoth={() => separate.mutate({ pair: [pair[0].id, pair[1].id], apart: true })}
              />
            </li>
          ))}
        </ul>
      )}
      {kept.length > 0 && (
        <details className="text-sm">
          <summary className="cursor-pointer rounded font-medium focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
            {t('gearPages.merge.kept', { count: kept.length })}
          </summary>
          <ul className="mt-2 divide-y divide-neutral-200 dark:divide-neutral-800">
            {kept.map(([a, b]) => {
              const name = t('gearPages.merge.pair', { a: label(a), b: label(b) })
              return (
                <li
                  key={`${a.id}:${b.id}`}
                  className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 py-2"
                >
                  <span className="min-w-0 wrap-anywhere">{name}</span>
                  <button
                    type="button"
                    className={linkClass}
                    aria-label={`${t('gearPages.merge.suggestAgain')}: ${name}`}
                    disabled={separate.isPending}
                    onClick={() => separate.mutate({ pair: [a.id, b.id], apart: false })}
                  >
                    {t('gearPages.merge.suggestAgain')}
                  </button>
                </li>
              )
            })}
          </ul>
        </details>
      )}
      {items.length > 1 && (
        <details className="text-sm">
          <summary className="cursor-pointer rounded font-medium focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
            {t('gearPages.merge.manual')}
          </summary>
          <div className="mt-2 space-y-3">
            <p className={mutedClass}>
              {t(workshop ? 'gearPages.merge.manualHintParts' : 'gearPages.merge.manualHint')}
            </p>
            <PairPicker items={items} onCompare={compare} />
          </div>
        </details>
      )}
      {onClose && (
        <button type="button" className={secondaryClass} onClick={onClose}>
          {t('common.close')}
        </button>
      )}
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
  disabled,
  onCompare,
  onKeepBoth,
}: {
  pair: readonly [Gear, Gear]
  label: (item: Gear) => string
  disabled: boolean
  onCompare: (source: WorkshopTarget, primary: WorkshopTarget) => void
  onKeepBoth: () => void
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
        <button type="button" className={secondaryClass} disabled={disabled} onClick={onKeepBoth}>
          {t('gearPages.merge.keepBoth')}
        </button>
      </div>
    </fieldset>
  )
}
