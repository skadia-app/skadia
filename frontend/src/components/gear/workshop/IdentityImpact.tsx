import { Fragment } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopOperation, WorkshopRow } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { useUser } from '@/providers/UserProvider'
import { RemoteSelection } from './RemoteSelection'
import { identityChanges, identityValues } from './identityChanges'
import { lookup, nameOf } from './rows'

/**
 * The master data a change records: the old and the new value of every field an edit changes, and everything entered
 * for new equipment or a new part.
 */
export function IdentityImpact({
  operations,
  rows,
  origin,
}: {
  operations?: readonly WorkshopOperation[] | null
  rows: readonly WorkshopRow[]
  /** The entries as they were when the user started changing them; a field saved elsewhere since then is marked. */
  origin?: readonly WorkshopRow[]
}) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const schema = useGearSchema()
  const { units } = useUser()
  const edits = (operations ?? []).flatMap(({ id, kind, target, data }) => {
    const row = kind === 'edit' && data?.identity && lookup(rows, target)
    if (!row || !data?.identity) return []
    const seen = lookup(origin ?? [], target)?.identity ?? row.identity
    const changed = identityChanges(schema, row, row.identity, data.identity, t, language, units)
    const unseen = new Set(identityChanges(schema, row, seen, row.identity, t, language, units).map(({ key }) => key))
    // The user's entry replaces a value they have not seen.
    const fields = changed.map(field => ({ ...field, elsewhere: unseen.has(field.key) }))
    return fields.length ? [{ id, name: nameOf(row), fields }] : []
  })
  const created = (operations ?? []).flatMap(({ id, kind, target, data }) => {
    if (kind !== 'create' || !data?.identity) return []
    const { name, typeKey, brand, model } = data.identity
    const row = { target, name, typeKey, brand, model, identity: data.identity } as WorkshopRow
    // The list of changes names the entry.
    const fields = identityValues(schema, row, data.identity, t, language, units).filter(({ key }) => key !== 'name')
    return fields.length ? [{ id, name, fields }] : []
  })
  const remotes = (operations ?? []).flatMap(({ id, data }) =>
    (data?.moves ?? []).flatMap(({ partId, remoteFunctions }) => {
      if (!remoteFunctions) return []
      const row = lookup(rows, { kind: 'part', id: partId })
      // Newly created devices already show their values above.
      return row ? [{ key: id + '/' + partId, name: nameOf(row), values: remoteFunctions }] : []
    }),
  )
  if (!edits.length && !created.length && !remotes.length) return null
  return (
    <section className="space-y-2 text-sm">
      <h3 className="font-medium">{t('workshop.detail.tabs.data')}</h3>
      {remotes.map(({ key, name, values }) => (
        <div key={key} className="flex flex-wrap gap-x-2">
          <span>{name}</span>
          <RemoteSelection values={values} />
        </div>
      ))}
      {edits.map(({ id, name, fields }) => (
        <table key={id} className="w-full table-fixed">
          <caption className={edits.length > 1 ? 'text-start font-medium' : 'sr-only'}>{name}</caption>
          <thead className="text-neutral-600 dark:text-neutral-400">
            <tr>
              {(['field', 'before', 'after'] as const).map(key => (
                <th key={key} scope="col" className="pe-2 text-start font-medium">
                  {t(`workshop.changes.preview.${key}`)}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {fields.map(field => (
              <tr key={field.key} className="border-t border-neutral-200 align-top dark:border-neutral-800">
                <th scope="row" className="py-1 pe-2 text-start font-normal wrap-anywhere">
                  {field.label}
                  {field.elsewhere && (
                    <span className="block text-xs text-amber-800 dark:text-amber-200">
                      {t('workshop.changes.preview.changedElsewhere')}
                    </span>
                  )}
                </th>
                {[field.before, field.after].map((value, index) => (
                  <td key={index} className="py-1 pe-2 whitespace-pre-wrap wrap-anywhere">
                    {value ?? '—'}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      ))}
      {created.map(({ id, name, fields }) => {
        const values = (
          <dl key={id} className="grid grid-cols-[minmax(0,2fr)_minmax(0,3fr)]">
            {fields.map(field => (
              <Fragment key={field.key}>
                <dt className="border-t border-neutral-200 py-1 pe-2 wrap-anywhere text-neutral-600 dark:border-neutral-800 dark:text-neutral-400">
                  {field.label}
                </dt>
                <dd className="border-t border-neutral-200 py-1 whitespace-pre-wrap wrap-anywhere dark:border-neutral-800">
                  {field.value}
                </dd>
              </Fragment>
            ))}
          </dl>
        )
        // A template creates many entries at once: each opens on request.
        return created.length === 1 ? (
          values
        ) : (
          <details key={id}>
            <summary className="cursor-pointer rounded py-0.5 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
              {t('workshop.changes.preview.newPart', { name })}
            </summary>
            <div className="ps-4 pb-2">{values}</div>
          </details>
        )
      })}
    </section>
  )
}
