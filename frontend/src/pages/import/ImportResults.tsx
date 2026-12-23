import { useTranslation } from 'react-i18next'
import type { ImportKindResult, ImportReviewNote } from './exportImportApi'
import { importCategoryLabel } from './importLabels'

const COUNTS = ['created', 'updated', 'skipped', 'open', 'failed'] as const

/** Reasons why items were not imported that have a text. */
const FAILURES = new Set([
  'file_unreadable',
  'file_not_stored',
  'entry_invalid',
  'entry_not_saved',
  'processing_incomplete',
  'module_aborted',
])

/** Failures of a kind that can be told to the account. */
export const knownFailures = (row: ImportKindResult) => (row.failures ?? []).filter(note => FAILURES.has(note.reason))

function NoteText({ text, note }: { text: string; note: ImportReviewNote }) {
  return (
    <div className="min-w-0 flex-1 basis-64 wrap-anywhere">
      <p className="text-neutral-800 dark:text-neutral-200">{text}</p>
      {note.names.length > 0 && (
        <p className="text-xs text-neutral-600 dark:text-neutral-400">
          {note.names.join(', ')}
          {note.count > note.names.length && ' …'}
        </p>
      )}
    </div>
  )
}

/** What became of the items of an export, and why some were not imported. */
export function ImportResults({ results }: { results: ImportKindResult[] }) {
  const { t, i18n } = useTranslation()
  const numbers = new Intl.NumberFormat(i18n.language)
  // Few kinds of items are corrected by an import, so their column appears only then.
  const counts = COUNTS.filter(count => count !== 'updated' || results.some(row => row.updated))
  const failures = results.flatMap(row => knownFailures(row).map(note => ({ kind: row.kind, note })))
  return (
    <div className="space-y-4">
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
      {failures.length > 0 && (
        <section aria-label={t('importsPage.results.failures.title')}>
          <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
            {t('importsPage.results.failures.title')}
          </h3>
          <ul className="mt-1 divide-y divide-neutral-200 text-sm dark:divide-neutral-800">
            {failures.map(({ kind, note }) => (
              <li key={`${kind}/${note.reason}`} className="py-2">
                <NoteText
                  text={t(`importsPage.results.failures.${note.reason}`, {
                    count: note.count,
                    kind: importCategoryLabel(kind, t),
                  })}
                  note={note}
                />
              </li>
            ))}
          </ul>
        </section>
      )}
    </div>
  )
}
