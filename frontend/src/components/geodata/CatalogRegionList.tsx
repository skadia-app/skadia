// "Land wählen": the catalogue as a multi-select list. Countries and
// territories are grouped by their top-level region (continent, or a
// top-level country such as Russia), subdivisions open below their country,
// and collections and continents form a separate group because they overlap
// countries. Entries no longer available upstream are not offered.
import { Fragment, useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronDown, ChevronRight } from 'lucide-react'
import type { GeoCatalogEntry } from '@/api/geodata'
import { regionName } from './geodataLabels'
import { fmtBytes } from '@/lib/format'

const inputClass =
  'rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-neutral-900 dark:text-neutral-100'
const linkButtonClass =
  'underline underline-offset-2 text-neutral-600 dark:text-neutral-300 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed'

/** Group key of collections and continents. */
const LARGE_GROUP = '__large'
/** Group key of entries without a top-level region (not expected from the server). */
const OTHER_GROUP = '__other'

interface Row {
  entry: GeoCatalogEntry
  name: string
  depth: number
  /** Subdivisions below this row. */
  children: GeoCatalogEntry[]
  /** Search results: the name of the country or region the entry lies in. */
  context?: string
}

interface Group {
  key: string
  title: string
  note?: string
  rows: Row[]
}

export interface CatalogRegionListProps {
  catalog: GeoCatalogEntry[] | undefined
  loading: boolean
  selected: string[]
  onChange: (ids: string[]) => void
  /**
   * One region at a time: the rows are radio buttons, choosing one replaces
   * the choice, and "select all visible" is not offered.
   */
  single?: boolean
  /** Text next to a region that is an area already (default: "bereits vorhanden"). */
  installedLabel?: string
  /** A region that is an area already can be chosen too (default: it cannot). */
  installedSelectable?: boolean
}

/** Catalogue index: offered entries, names, and subdivisions per country or subdivision. */
function useCatalogIndex(catalog: GeoCatalogEntry[] | undefined, language: string) {
  return useMemo(() => {
    const all = catalog ?? []
    const byId = new Map(all.map(e => [e.id, e]))
    const offered = all.filter(e => !e.source_missing)
    const names = new Map(offered.map(e => [e.id, regionName(e)]))
    const nameOf = (e: GeoCatalogEntry) => names.get(e.id) ?? regionName(e)
    const byName = (a: GeoCatalogEntry, b: GeoCatalogEntry) => nameOf(a).localeCompare(nameOf(b), language)

    // A subdivision opens below the nearest country or subdivision among its
    // ancestors (collections in between are skipped).
    const children = new Map<string, GeoCatalogEntry[]>()
    const holderOf = (e: GeoCatalogEntry): GeoCatalogEntry | undefined => {
      let p = byId.get(e.parent)
      const seen = new Set<string>()
      while (p && !seen.has(p.id)) {
        if (p.class === 'country' || p.class === 'subdivision') return p
        seen.add(p.id)
        p = byId.get(p.parent)
      }
      return undefined
    }
    for (const e of offered) {
      if (e.class !== 'subdivision') continue
      const holder = holderOf(e)
      if (!holder) continue
      children.set(holder.id, [...(children.get(holder.id) ?? []), e])
    }
    for (const list of children.values()) list.sort(byName)

    // Search context: the nearest country (or the top-level region) of an entry.
    const contextOf = (e: GeoCatalogEntry): string | undefined => {
      if (e.class === 'subdivision') {
        let p = byId.get(e.parent)
        const seen = new Set<string>()
        while (p && !seen.has(p.id)) {
          if (p.class === 'country') return regionName(p)
          seen.add(p.id)
          p = byId.get(p.parent)
        }
      }
      if (e.continent && e.continent !== e.id) {
        const top = byId.get(e.continent)
        return regionName(top ?? { id: e.continent })
      }
      return undefined
    }
    return { offered, nameOf, byName, children, contextOf }
  }, [catalog, language])
}

export default function CatalogRegionList({
  catalog,
  loading,
  selected,
  onChange,
  single = false,
  installedLabel,
  installedSelectable = false,
}: CatalogRegionListProps) {
  const { t, i18n } = useTranslation()
  const language = i18n.language || 'de'
  const searchId = useId()
  const radioName = useId()
  const groupFilterId = useId()
  const headingPrefix = useId()
  const [search, setSearch] = useState('')
  const [groupFilter, setGroupFilter] = useState('')
  const [expanded, setExpanded] = useState<Set<string>>(() => new Set())

  const { offered, nameOf, byName, children, contextOf } = useCatalogIndex(catalog, language)

  /** Countries and territories per top-level region. */
  const regionGroups = useMemo(() => {
    const groups = new Map<string, GeoCatalogEntry[]>()
    for (const e of offered) {
      if (e.class !== 'country' && e.class !== 'territory') continue
      const key = e.continent || OTHER_GROUP
      groups.set(key, [...(groups.get(key) ?? []), e])
    }
    const titleOf = (key: string) =>
      key === OTHER_GROUP ? t('geodata.dialog.groupOther') : regionName(offered.find(e => e.id === key) ?? { id: key })
    return [...groups.entries()]
      .map(([key, entries]) => ({ key, title: titleOf(key), entries: [...entries].sort(byName) }))
      .sort((a, b) => a.title.localeCompare(b.title, language))
  }, [offered, byName, language, t])

  const large = useMemo(
    () => offered.filter(e => e.class === 'collection' || e.class === 'continent').sort(byName),
    [offered, byName],
  )

  const query = search.trim().toLocaleLowerCase(language)

  const groups: Group[] = useMemo(() => {
    if (query) {
      const matches = offered
        .filter(e => [nameOf(e), e.name, e.label, e.id].some(name => name.toLocaleLowerCase(language).includes(query)))
        .sort(byName)
        .map(e => ({ entry: e, name: nameOf(e), depth: 0, children: [], context: contextOf(e) }))
      return matches.length > 0 ? [{ key: 'search', title: t('geodata.dialog.searchResults'), rows: matches }] : []
    }
    const rowsOf = (entries: GeoCatalogEntry[], depth: number): Row[] =>
      entries.flatMap(e => {
        const kids = children.get(e.id) ?? []
        const row: Row = { entry: e, name: nameOf(e), depth, children: kids }
        return expanded.has(e.id) ? [row, ...rowsOf(kids, depth + 1)] : [row]
      })
    const out: Group[] = regionGroups
      .filter(g => !groupFilter || g.key === groupFilter)
      .map(g => ({ key: g.key, title: g.title, rows: rowsOf(g.entries, 0) }))
    if (large.length > 0 && (!groupFilter || groupFilter === LARGE_GROUP)) {
      out.push({
        key: LARGE_GROUP,
        title: t('geodata.dialog.largeGroup'),
        note: t('geodata.dialog.largeGroupNote'),
        rows: rowsOf(large, 0),
      })
    }
    return out
  }, [query, offered, nameOf, byName, contextOf, children, expanded, regionGroups, groupFilter, large, language, t])

  const visibleSelectable = groups.flatMap(g => g.rows.map(r => r.entry)).filter(e => !e.installed)
  const narrowed = query !== '' || groupFilter !== ''

  function toggle(id: string, checked: boolean) {
    if (single) onChange(checked ? [id] : [])
    else onChange(checked ? [...selected.filter(x => x !== id), id] : selected.filter(x => x !== id))
  }

  function toggleExpanded(id: string) {
    setExpanded(prev => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap gap-2">
        <label htmlFor={searchId} className="sr-only">
          {t('geodata.dialog.search')}
        </label>
        <input
          id={searchId}
          type="search"
          value={search}
          onChange={e => setSearch(e.target.value)}
          placeholder={t('geodata.dialog.searchPlaceholder')}
          className={`${inputClass} flex-1 min-w-40`}
        />
        <label htmlFor={groupFilterId} className="sr-only">
          {t('geodata.dialog.continent')}
        </label>
        <select
          id={groupFilterId}
          value={groupFilter}
          onChange={e => setGroupFilter(e.target.value)}
          disabled={query !== ''}
          className={`${inputClass} max-w-full`}
        >
          <option value="">{t('geodata.dialog.allContinents')}</option>
          {regionGroups.map(g => (
            <option key={g.key} value={g.key}>
              {g.title}
            </option>
          ))}
          {large.length > 0 && <option value={LARGE_GROUP}>{t('geodata.dialog.largeGroup')}</option>}
        </select>
      </div>
      <div className="max-h-72 overflow-y-auto rounded-md border border-neutral-200 dark:border-neutral-800">
        {loading ? (
          <p className="p-3 text-xs text-neutral-500">{t('geodata.dialog.catalogLoading')}</p>
        ) : groups.length === 0 ? (
          <p className="p-3 text-xs text-neutral-500">{t('geodata.dialog.noRegions')}</p>
        ) : (
          groups.map(g => {
            const headingId = `${headingPrefix}-${g.key}`
            return (
              <Fragment key={g.key}>
                <div className="sticky top-0 z-10 border-b border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900 px-3 py-1">
                  <p
                    id={headingId}
                    className="text-xs font-semibold uppercase tracking-wide text-neutral-500 dark:text-neutral-400"
                  >
                    {g.title}
                  </p>
                  {g.note && <p className="text-xs text-neutral-500 dark:text-neutral-400">{g.note}</p>}
                </div>
                <ul aria-labelledby={headingId}>
                  {g.rows.map(row => (
                    <RegionRow
                      key={row.entry.id}
                      row={row}
                      checked={selected.includes(row.entry.id)}
                      expanded={expanded.has(row.entry.id)}
                      onToggle={toggle}
                      onToggleExpanded={toggleExpanded}
                      installedLabel={installedLabel}
                      selectable={installedSelectable || !row.entry.installed}
                      radioName={single ? radioName : undefined}
                    />
                  ))}
                </ul>
              </Fragment>
            )
          })
        )}
      </div>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
        {narrowed && !single && (
          <button
            type="button"
            className={linkButtonClass}
            disabled={visibleSelectable.every(e => selected.includes(e.id))}
            onClick={() =>
              onChange([...selected, ...visibleSelectable.map(e => e.id).filter(id => !selected.includes(id))])
            }
          >
            {t('geodata.dialog.selectVisible')}
          </button>
        )}
        <button type="button" className={linkButtonClass} disabled={selected.length === 0} onClick={() => onChange([])}>
          {t('geodata.dialog.clearSelection')}
        </button>
      </div>
    </div>
  )
}

function RegionRow({
  row,
  checked,
  expanded,
  onToggle,
  onToggleExpanded,
  installedLabel,
  selectable,
  radioName,
}: {
  row: Row
  checked: boolean
  expanded: boolean
  onToggle: (id: string, checked: boolean) => void
  onToggleExpanded: (id: string) => void
  installedLabel?: string
  selectable: boolean
  /** Name of the radio group in single mode; checkboxes without one. */
  radioName?: string
}) {
  const { t } = useTranslation()
  const { entry, name, depth, children, context } = row
  return (
    <li
      className={`flex items-center gap-1 pr-3 text-sm ${checked ? 'bg-neutral-100 dark:bg-neutral-800' : ''}`}
      style={{ paddingLeft: `${0.5 + depth * 1.25}rem` }}
    >
      {children.length > 0 ? (
        <button
          type="button"
          className="rounded p-0.5 text-neutral-500 hover:text-neutral-800 dark:hover:text-neutral-200 cursor-pointer"
          aria-expanded={expanded}
          aria-label={t('geodata.dialog.showSubdivisions', { name })}
          onClick={() => onToggleExpanded(entry.id)}
        >
          {expanded ? <ChevronDown size={14} aria-hidden="true" /> : <ChevronRight size={14} aria-hidden="true" />}
        </button>
      ) : (
        <span className="w-[18px] shrink-0" aria-hidden="true" />
      )}
      <label
        className={`flex min-w-0 flex-1 items-center justify-between gap-3 py-1.5 ${
          selectable
            ? 'cursor-pointer hover:bg-neutral-50 dark:hover:bg-neutral-800/60'
            : 'text-neutral-400 dark:text-neutral-500'
        }`}
      >
        <span className="flex items-center gap-2">
          <input
            type={radioName ? 'radio' : 'checkbox'}
            name={radioName}
            className="shrink-0 accent-accent-DEFAULT"
            value={entry.id}
            checked={checked}
            disabled={!selectable}
            onChange={e => onToggle(entry.id, e.target.checked)}
          />
          {name}
          {context && <span className="text-xs text-neutral-500 dark:text-neutral-400">{context}</span>}
          {entry.installed && (
            <span className="text-xs text-neutral-500 dark:text-neutral-400">
              {installedLabel ?? t('geodata.dialog.installed')}
            </span>
          )}
        </span>
        {entry.size_mb > 0 && (
          <span className="text-xs tabular-nums text-neutral-500 dark:text-neutral-400">
            {fmtBytes(entry.size_mb * 1024 * 1024)}
          </span>
        )}
      </label>
    </li>
  )
}
