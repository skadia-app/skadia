import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { componentTypeLabel } from '@/lib/gearSchemaHelpers'
import { nameOf } from '../rows'
import type { CostRow } from './types'

/** Localized label of a part type from the effective catalog, including the person's own types. */
export function useComponentTypeLabel() {
  const { i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  return (id: string) => componentTypeLabel(schema, id, language) ?? id
}

/** Equipment first, then parts by their type, so a long list stays easy to scan. */
export function subjectGroups(
  rows: readonly CostRow[],
  typeLabel: (id: string) => string,
  t: (key: string) => string,
  language: string,
) {
  const byName = (a: CostRow, b: CostRow) => nameOf(a).localeCompare(nameOf(b), language)
  const gear = rows.filter(row => row.target.kind === 'gear').sort(byName)
  const parts = new Map<string, CostRow[]>()
  for (const row of rows) {
    if (row.target.kind !== 'part') continue
    const key = row.typeKey ?? ''
    parts.set(key, [...(parts.get(key) ?? []), row])
  }
  const typed = [...parts.entries()]
    .filter(([key]) => key)
    .map(([key, list]) => ({ key: `type:${key}`, label: typeLabel(key), rows: list.sort(byName) }))
    .sort((a, b) => a.label.localeCompare(b.label, language))
  return [
    ...(gear.length ? [{ key: 'gear', label: t('workshop.changes.targets.gear'), rows: gear }] : []),
    ...typed,
    ...(parts.get('')?.length
      ? [{ key: 'other', label: t('workshop.parts.otherGroup'), rows: parts.get('')!.sort(byName) }]
      : []),
  ]
}
