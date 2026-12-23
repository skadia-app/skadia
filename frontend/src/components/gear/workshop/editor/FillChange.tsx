import { useTranslation } from 'react-i18next'
import type { WorkshopFill } from '@/api/workshop'
import { formatVolume } from '../format'
import { mutedClass } from '../controls'
import { fillMl, type FillDraft } from './plan'

/**
 * How much is filled in now and after the change, before anything is saved.
 * Without a recorded first fill the amounts are what was added at least.
 */
export function FillChange({
  fill,
  change,
  draft,
}: {
  fill?: WorkshopFill
  change: 'refill' | 'renew' | 'discard'
  draft?: FillDraft
}) {
  const { t, i18n } = useTranslation()
  if (!fill) return null
  const atLeast = fill.initialMl === undefined
  const before = (fill.initialMl ?? 0) + fill.refilledMl
  const amount = fillMl(draft)
  const text = (ml: number, open = atLeast) => {
    const value = formatVolume(ml, i18n.language)
    return open ? t('workshop.editor.fill.atLeast', { value }) : value
  }
  let after = '—'
  if (change === 'discard') after = t('workshop.editor.fill.empty')
  else if (amount > 0) after = change === 'renew' ? text(amount, false) : text(before + amount)
  return (
    <dl className="grid grid-cols-2 gap-3 text-sm tabular-nums">
      <div>
        <dt className={mutedClass}>{t('workshop.editor.fill.before')}</dt>
        <dd className="font-medium">{atLeast && !before ? t('workshop.parts.fill.initialUnknown') : text(before)}</dd>
      </div>
      <div>
        <dt className={mutedClass}>{t('workshop.editor.fill.after')}</dt>
        <dd className="font-medium" aria-live="polite">
          {after}
        </dd>
      </div>
    </dl>
  )
}
