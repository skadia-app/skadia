import type { WorkshopChange, WorkshopRow } from '@/api/workshop'
import { type PersonalCatalog, useGearSchema } from '@/lib/gearSchema'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { mutedClass } from '../controls'
import { compareCatalog, type EntryChange } from './compare'
import { useLabels } from './controls'
import { mergeDraft } from './model'
import { usageIndex, usageText } from './usage'

/** The catalog a batch saves, if it changes the catalog. */
export function savedCatalog(changes: readonly WorkshopChange<object>[]) {
  const data = changes.find(change => change.kind === 'catalog')?.data as { catalog?: PersonalCatalog } | undefined
  return data?.catalog
}

/** What a change of the personal catalog does to its entries, and what it leaves alone. */
export function CatalogImpact({
  changes,
  rows,
}: {
  changes: readonly WorkshopChange<object>[]
  rows: readonly WorkshopRow[]
}) {
  const { t, language } = useLabels()
  const units = useUnitFormatters()
  const schema = useGearSchema()
  const draft = savedCatalog(changes)
  if (!draft) return null
  const next = mergeDraft(schema, draft)
  const entries = compareCatalog(schema, draft, { language, t, units })
  const usage = (entry: EntryChange) =>
    usageText(usageIndex(entry.status === 'removed' ? schema : next, entry.kind, rows, language)(entry.key), t)
  return (
    <section className="space-y-4 text-sm">
      <h3 className="font-medium">{t('workshop.catalog.comparison.title')}</h3>
      {!entries.length && <p>{t('workshop.catalog.comparison.none')}</p>}
      {entries.map(entry => (
        <article key={entry.kind + entry.key} className="min-w-0 space-y-2 wrap-anywhere">
          <h4 className="font-medium">
            {entry.name}{' '}
            <span className={'font-normal ' + mutedClass}>{t('workshop.catalog.comparison.' + entry.status)}</span>
          </h4>
          {!!entry.differences.length && (
            <table className="w-full table-fixed text-left">
              <thead>
                <tr className={'align-bottom ' + mutedClass}>
                  <th scope="col" className="py-1 pr-3 font-normal">
                    {t('workshop.catalog.comparison.detail')}
                  </th>
                  {entry.status === 'changed' && (
                    <th scope="col" className="py-1 pr-3 font-normal">
                      {t('workshop.changes.preview.before')}
                    </th>
                  )}
                  <th scope="col" className={'py-1 font-normal ' + (entry.status === 'changed' ? '' : 'w-2/3')}>
                    {t(
                      entry.status === 'changed'
                        ? 'workshop.changes.preview.after'
                        : 'workshop.catalog.comparison.value',
                    )}
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-neutral-200 dark:divide-neutral-700">
                {entry.differences.map(item => (
                  <tr key={item.key} className="align-top">
                    <th scope="row" className="py-1.5 pr-3 font-normal">
                      {item.label}
                    </th>
                    {entry.status === 'changed' && <td className="py-1.5 pr-3">{item.before || '–'}</td>}
                    <td className="py-1.5">{item.after || '–'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          {entry.status === 'changed' && !entry.differences.length && <p>{t('workshop.catalog.comparison.other')}</p>}
          <p className={mutedClass}>
            {t('workshop.catalog.usage.label')}: {usage(entry)}
          </p>
          <p className={mutedClass}>
            {t(entry.status === 'removed' ? 'workshop.catalog.removalHelp' : 'workshop.catalog.effect.' + entry.kind)}
          </p>
        </article>
      ))}
    </section>
  )
}
