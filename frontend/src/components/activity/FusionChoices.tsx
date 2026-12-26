import { ChevronRight } from 'lucide-react'
import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { FUSION_FIELDS } from '@/components/fusion/FusionFieldTable'
import type { useFusionChoices } from '@/hooks/useFusionChoices'

interface Props {
  choices: ReturnType<typeof useFusionChoices>
  labels: ReadonlyMap<string, string>
}

export function FusionChoices({ choices, labels }: Props) {
  const { t } = useTranslation()
  const panel = useId()
  const { fields, loading, open, toggle, available } = choices
  if (!available) return null
  const rows = fields.map(({ key, labelKey, ids, invalid }) => {
    const gps = key === FUSION_FIELDS.GPS
    const possible = !invalid && ids.length > 0 && (gps || ids.length === 1)
    const pending = possible && ids.some(id => loading.has(id))
    const confirmed = possible && ids.every(id => labels.has(id))
    const name = confirmed ? (ids.length > 1 ? t('activityDetail.overview.combined') : labels.get(ids[0])) : undefined
    return {
      key,
      field: gps && confirmed && ids.length === 1 ? t('activityDetail.overview.savedGps') : t(labelKey),
      name,
      pending,
    }
  })
  return (
    <div className="mt-3 text-sm text-neutral-700 dark:text-neutral-300">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={panel}
        onClick={toggle}
        className="flex items-center gap-1 rounded text-left font-medium hover:underline focus-visible:ring-2 focus-visible:ring-accent-DEFAULT cursor-pointer"
      >
        <ChevronRight className={open ? 'h-4 w-4 rotate-90' : 'h-4 w-4'} aria-hidden="true" />
        {t('activityDetail.overview.selectedAtMerge')}
      </button>
      <div id={panel} hidden={!open} className="mt-2 wrap-anywhere">
        {open && (
          <>
            {rows.some(row => row.name || row.pending) ? (
              <dl className="grid gap-x-6 gap-y-1 sm:grid-cols-2">
                {rows.map(({ key, field, name, pending }) => (
                  <div key={key} className="grid grid-cols-2 items-baseline gap-2">
                    <dt className="text-neutral-500 dark:text-neutral-400">{field}</dt>
                    <dd>{pending ? t('common.loading') : (name ?? t('common.unknown'))}</dd>
                  </div>
                ))}
              </dl>
            ) : (
              <p>{t('common.unknown')}</p>
            )}
            <p className="mt-2 text-xs text-neutral-600 dark:text-neutral-400">
              {t('activityDetail.overview.otherTotals')}
            </p>
          </>
        )}
      </div>
    </div>
  )
}
