import { Check } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { RecordingGroupMember } from '@/api/types'
import type { QualityTier, ValueCandidate, ValueMetricName, ValueMetricState } from '@/api/valueCheck'
import { groupMemberName, useValueFormatters } from '@/lib/valueCheckFormat'
import { fileOriginKey, qualityReasonKey, sourceKey } from '@/lib/valueCheckLabels'
import { cn } from '@/lib/utils'

// Status badge colours as in the readiness card (green / amber / neutral).
const QUALITY_CLASSES: Record<QualityTier, string> = {
  good: 'bg-green-100 text-green-700 dark:bg-green-900/30 dark:text-green-300',
  fair: 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-300',
  poor: 'bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400',
}

/** Quality tier of a candidate as a small pill. */
export function QualityPill({ tier }: { tier: QualityTier }) {
  const { t } = useTranslation()
  return (
    <span
      className={cn(
        'inline-flex items-center whitespace-nowrap px-1.5 py-0.5 rounded text-[10px] font-medium',
        QUALITY_CLASSES[tier],
      )}
    >
      {t(`valueCheck.quality.${tier}`)}
    </span>
  )
}

interface ValueCandidateTableProps {
  metric: ValueMetricName
  state: ValueMetricState
  /** Members of the activity's recording group: names the group candidates. */
  groupMembers?: readonly RecordingGroupMember[]
}

function isEffective(state: ValueMetricState, c: ValueCandidate): boolean {
  if (state.effective_source !== c.source) return false
  if (c.source !== 'group') return true
  return state.decision?.source_activity_id === c.source_activity_id
}

/** Imported value and every candidate of one metric, the effective one marked. */
export function ValueCandidateTable({ metric, state, groupMembers }: ValueCandidateTableProps) {
  const { t } = useTranslation()
  const fmt = useValueFormatters()
  const fileOrigin = state.file_value == null ? null : state.file_origin
  // Elevation shows gain and loss, signed so the two lines read apart.
  const gain = (v: number | null | undefined) =>
    metric === 'elevation' && v != null ? `+${fmt.value(metric, v)}` : fmt.value(metric, v)
  const loss = (v: number | null | undefined) =>
    metric === 'elevation' && v != null ? `\u2212${fmt.value(metric, v)}` : null

  const rows = [
    {
      key: 'file',
      label: t(sourceKey(metric, 'file', fileOrigin)),
      sub: fileOrigin ? t(fileOriginKey(fileOrigin)) : null,
      value: gain(state.file_value),
      lossValue: loss(state.file_loss_value),
      tier: null as QualityTier | null,
      reasons: [] as string[],
      current: state.effective_source === 'file',
    },
    ...state.candidates.map((c, i) => ({
      key: `${c.source}-${c.source_activity_id ?? i}`,
      label: t(sourceKey(metric, c.source, state.file_origin)),
      sub:
        c.source === 'group'
          ? groupMemberName(groupMembers, c.source_activity_id)
          : c.method
            ? t(`valueCheck.movingMethod.${c.method}`)
            : null,
      value: gain(c.value),
      lossValue: loss(c.loss_value),
      tier: c.quality.tier,
      reasons: c.quality.reasons ?? [],
      current: isEffective(state, c),
    })),
  ]

  return (
    <div className="overflow-x-auto">
      <table className="w-full text-left text-xs">
        <thead className="text-neutral-500 dark:text-neutral-400">
          <tr className="border-b border-neutral-200 dark:border-neutral-800">
            <th scope="col" className="py-1.5 pr-3 font-medium">
              {t('valueCheck.details.source')}
            </th>
            <th scope="col" className="py-1.5 pr-3 font-medium text-right">
              {t('valueCheck.details.value')}
            </th>
            <th scope="col" className="py-1.5 pr-3 font-medium">
              {t('valueCheck.details.quality')}
            </th>
            <th scope="col" className="py-1.5 font-medium">
              {t('valueCheck.details.reasons')}
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.map(r => (
            <tr
              key={r.key}
              className={cn(
                'border-b border-neutral-100 align-top last:border-0 dark:border-neutral-800/60',
                r.current && 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15',
              )}
              aria-current={r.current ? 'true' : undefined}
            >
              <td className="py-1.5 pr-3">
                <div className="flex flex-wrap items-center gap-x-1.5 font-medium text-neutral-800 dark:text-neutral-200">
                  {r.label}
                  {r.current && (
                    <span className="inline-flex items-center gap-0.5 whitespace-nowrap text-xs font-medium text-accent-600 dark:text-accent-400">
                      <Check className="h-3 w-3" aria-hidden="true" />
                      {t('valueCheck.details.current')}
                    </span>
                  )}
                </div>
                {r.sub && <div className="text-neutral-500 dark:text-neutral-400">{r.sub}</div>}
              </td>
              <td className="whitespace-nowrap py-1.5 pr-3 text-right tabular-nums text-neutral-900 dark:text-neutral-100">
                <div>{r.value}</div>
                {r.lossValue && <div className="text-neutral-500 dark:text-neutral-400">{r.lossValue}</div>}
              </td>
              <td className="py-1.5 pr-3">{r.tier && <QualityPill tier={r.tier} />}</td>
              <td className="py-1.5 text-neutral-600 dark:text-neutral-400">
                {r.reasons.length > 0 && (
                  <ul className="space-y-0.5">
                    {r.reasons.map(code => (
                      <li key={code}>{t(qualityReasonKey(code))}</li>
                    ))}
                  </ul>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
