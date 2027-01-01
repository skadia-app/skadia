import { useTranslation } from 'react-i18next'
import type { ImportKindResult, ImportReviewNote } from './exportImportApi'
import { importCategoryLabel } from './importLabels'
import { fmtNumber } from '@/lib/format'

const COUNTS = ['created', 'updated', 'skipped', 'open', 'failed'] as const

/** Where the account settles what an import left open. */
const REVIEW_LINKS: Record<string, string> = {
  gear_match: '/gear',
  gear_type: '/gear',
  purchase_date: '/gear',
  part_gear: '/gear',
  part_type: '/gear?tab=review',
  part_place: '/gear',
  activity_gear: '/gear?tab=review',
  known_activity_gear: '/gear?tab=review',
  new_activity_gear: '/gear?tab=review',
  inactive_gear: '/gear',
  similar: '/gear',
  route_sport: '/routes',
  profile_ftp: '/workshop/profile',
  edits_kept: '/activities',
  not_trimmed: '/activities',
  shared_recording: '/activities',
  id_taken: '/activities',
}

/** Notes on what the account has deleted. There is no page to settle them on. */
const LEFT_OUT = new Set(['deleted', 'recording_deleted', 'route_deleted', 'media_deleted', 'legs_kept'])

/** Reasons why items were not imported that have a text. */
const FAILURES = new Set([
  'file_download_failed',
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

/** What became of the items of an export, and what the account has to check. */
export function ImportResults({ results }: { results: ImportKindResult[] }) {
  const { t, i18n } = useTranslation()
  const numbers = (value: number) => fmtNumber(value, {}, i18n.language)
  // Few kinds of items are corrected by an import, so their column appears only then.
  const counts = COUNTS.filter(count => count !== 'updated' || results.some(row => row.updated))
  const reviews = results.flatMap(row => row.review ?? [])
  const notes = reviews.filter(note => note.reason in REVIEW_LINKS)
  const leftOut = reviews.filter(note => LEFT_OUT.has(note.reason))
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
                    {numbers(row[count] ?? 0)}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {leftOut.map(note => (
        <div key={note.reason} className="text-sm">
          <NoteText text={t(`importsPage.results.reasons.${note.reason}`, { count: note.count })} note={note} />
        </div>
      ))}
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
      {notes.length > 0 && (
        <section aria-label={t('importsPage.results.review')}>
          <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
            {t('importsPage.results.review')}
          </h3>
          <ul className="mt-1 divide-y divide-neutral-200 text-sm dark:divide-neutral-800">
            {notes.map(note => {
              const text = t(`importsPage.results.reasons.${note.reason}`, { count: note.count })
              return (
                <li key={note.reason} className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1 py-2">
                  <NoteText text={text} note={note} />
                  <a
                    href={REVIEW_LINKS[note.reason]}
                    aria-label={`${t('importsPage.results.check')}: ${text}`}
                    className="font-medium text-accent-DEFAULT hover:underline"
                  >
                    {t('importsPage.results.check')}
                  </a>
                </li>
              )
            })}
          </ul>
        </section>
      )}
    </div>
  )
}
