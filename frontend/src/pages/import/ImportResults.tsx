import { useTranslation } from 'react-i18next'
import type { ImportKindResult } from './exportImportApi'
import { importCategoryLabel } from './importLabels'

const COUNTS = ['created', 'updated', 'skipped', 'open', 'failed'] as const

/** What became of the items of an export. */
export function ImportResults({ results }: { results: ImportKindResult[] }) {
  const { t, i18n } = useTranslation()
  const numbers = new Intl.NumberFormat(i18n.language)
  // Few kinds of items are corrected by an import, so their column appears only then.
  const counts = COUNTS.filter(count => count !== 'updated' || results.some(row => row.updated))
  return (
    <div className="overflow-x-auto rounded-lg border border-neutral-200 dark:border-neutral-800">
      <table className="w-full text-xs tabular-nums sm:text-sm">
        <caption className="sr-only">{t('importsPage.results.title')}</caption>
        <thead className="bg-neutral-50 dark:bg-neutral-900">
          <tr>
            <th scope="col" className="px-2 py-1.5 sm:px-3 text-start font-medium">
              {t('importsPage.results.kind')}
            </th>
            {counts.map(count => (
              <th key={count} scope="col" className="px-2 py-1.5 sm:px-3 text-end font-medium">
                {t(`importsPage.results.${count}`)}
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="divide-y divide-neutral-200 dark:divide-neutral-800">
          {results.map(row => (
            <tr key={row.kind}>
              <th scope="row" className="px-2 py-1.5 sm:px-3 text-start font-normal">
                {importCategoryLabel(row.kind, t)}
              </th>
              {counts.map(count => (
                <td
                  key={count}
                  className={`px-2 py-1.5 sm:px-3 text-end ${
                    !row[count]
                      ? 'text-neutral-400 dark:text-neutral-500'
                      : count === 'failed'
                        ? 'font-medium text-red-600 dark:text-red-400'
                        : ''
                  }`}
                >
                  {numbers.format(row[count] ?? 0)}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
