import { useEffect, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { Plus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import {
  useWorkshopPages,
  type WorkshopFilters,
  type WorkshopQuery,
  type WorkshopRow,
  type WorkshopView,
} from '@/api/workshop'
import { ModalShell } from '@/components/ui/ModalShell'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { componentTypeMap } from '@/lib/gearSchemaHelpers'
import { useCurrentUserId } from '@/providers/UserProvider'
import { gearTemplate } from './editor/catalog'
import { PartDetail } from './PartDetail'
import { PartGroups } from './PartRows'
import {
  partPositionLabel,
  preferredPartMetrics,
  type WorkshopPartChange,
  type WorkshopPartMaintenance,
} from './partPresentation'
import { primaryClass } from './controls'
import type { useWorkshopSelection } from './selection'
import { Loading, LoadMore } from './readState'
import { useMediaQuery } from '@/hooks/useMediaQuery'

export interface PartsProps {
  query: WorkshopFilters
  view?: WorkshopView
  selection: ReturnType<typeof useWorkshopSelection>
  selectedPartId?: string | null
  onSelect: (id: string | null) => void
  onChange?: WorkshopPartChange
  maintenance?: ReadonlyMap<string, WorkshopPartMaintenance>
  equipmentNames?: ReadonlyMap<string, string>
  renderDetail?: (
    partId: string,
    close: () => void,
    /** Shows another part instead. */
    select: (partId: string) => void,
  ) => ReactNode
  renderImage?: (part: WorkshopRow) => ReactNode
  /** Ways to get the first parts, shown where there are none yet. */
  firstParts?: ReactNode
}

const wideScreen = '(min-width: 64rem)'
type PartPreferences = { collapsed: string[] }

function readPartPreferences(key: string): PartPreferences {
  try {
    const stored = JSON.parse(localStorage.getItem(key) ?? '{}') as Partial<PartPreferences> | null
    return {
      collapsed: Array.isArray(stored?.collapsed) ? stored.collapsed.filter(key => typeof key === 'string') : [],
    }
  } catch {
    return { collapsed: [] }
  }
}

export function Parts(props: PartsProps) {
  const user = useCurrentUserId()
  const storageKey = `skadia-workshop-parts:${user}:${props.query.gear ?? 'inventory'}`
  return <ScopedParts key={storageKey} {...props} storageKey={storageKey} />
}

function ScopedParts({
  query,
  view,
  selection,
  selectedPartId,
  onSelect,
  onChange,
  maintenance,
  equipmentNames,
  renderDetail,
  renderImage,
  firstParts,
  storageKey,
}: PartsProps & { storageKey: string }) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const schema = useGearSchema()
  const [prefs, setPrefs] = useState(() => readPartPreferences(storageKey))
  const wide = useMediaQuery(wideScreen)
  const mount =
    query.mount ?? (selection.historical ? 'asOf' : query.gear ? (selection.range.from ? 'period' : 'current') : 'all')
  const effectiveMount = (query.gear || query.position) && mount === 'all' ? 'period' : mount
  const types = componentTypeMap(schema)
  const request = {
    ...query,
    ...selection.range,
    part: undefined,
    interval: undefined,
    section: 'items',
    mount: effectiveMount,
    limit: 100,
  } satisfies WorkshopQuery
  const enabled = selection.rangeValid && selection.asOfValid
  const page = useWorkshopPages(request, enabled)
  const first = page.data?.pages[0]
  const currentView = first ?? (enabled ? view : undefined)
  const loaded = page.data?.pages.flatMap(page => page.items) ?? currentView?.items ?? []
  const rows = loaded.filter(row => row.target.kind === 'part')
  const gearRow = currentView?.gear ?? view?.gear
  const template = gearRow && gearTemplate(schema, gearRow.typeKey)
  const metrics = preferredPartMetrics(template?.metrics)
  const count = query.gear ? currentView?.counts.items : page.hasNextPage ? undefined : rows.length

  useEffect(() => {
    try {
      localStorage.setItem(storageKey, JSON.stringify(prefs))
    } catch {
      /* Preferences still work in memory. */
    }
  }, [storageKey, prefs])

  const isCollapsed = (key: string) => prefs.collapsed.includes(key)
  function toggleGroup(key: string) {
    setPrefs(previous => ({
      ...previous,
      collapsed: previous.collapsed.includes(key)
        ? previous.collapsed.filter(item => item !== key)
        : [...previous.collapsed, key],
    }))
  }
  const closePart = () => onSelect(null)
  const detail = selectedPartId
    ? (renderDetail?.(selectedPartId, closePart, onSelect) ?? (
        <PartDetail
          key={selectedPartId}
          partId={selectedPartId}
          query={request}
          selection={selection}
          onClose={closePart}
          onChange={onChange}
          maintenance={maintenance?.get(selectedPartId)}
          equipmentNames={equipmentNames}
          positionLabel={value => partPositionLabel(value, template, language, schema)}
        />
      ))
    : null

  const rowProps = {
    rows,
    selectedPartId,
    onSelect,
    metrics,
    maintenance,
    equipmentNames,
    gearId: query.gear,
    types,
    renderImage,
    zone: currentView?.zone ?? 'UTC',
    template,
    mount: effectiveMount,
    onChange: selection.historical ? undefined : onChange,
  }

  const canAdd = !!onChange && !selection.historical
  const addButton = canAdd && (
    <button type="button" className={`${primaryClass} shrink-0 whitespace-nowrap`} onClick={() => onChange('create')}>
      <Plus className="size-4" aria-hidden="true" />
      {t('workshop.parts.actions.create')}
    </button>
  )
  return (
    <section className="min-w-0 space-y-3" aria-label={t('workshop.parts.title')}>
      <div className="flex min-w-0 flex-wrap items-center justify-between gap-2 empty:hidden">
        {!!count && (
          <p role="status" className="text-xs text-neutral-500 dark:text-neutral-400">
            {t('workshop.parts.matches', { count })}
          </p>
        )}
        {addButton}
      </div>
      <div className="min-w-0 space-y-2">
        {enabled && page.isPending && (!currentView || (!rows.length && !!currentView.counts.items)) && (
          <Loading rows={rows.length ? undefined : 6} />
        )}
        {enabled && !rows.length && !page.hasNextPage && !page.isPending && !page.isError && (
          <div className="space-y-2 rounded-lg border border-neutral-200 px-4 py-4 text-sm dark:border-neutral-800">
            <p>{t('workshop.parts.empty')}</p>
            {firstParts}
          </div>
        )}
        {!!rows.length && (
          <PartGroups {...rowProps} isCollapsed={isCollapsed} onToggle={toggleGroup} expandResults={false} />
        )}
        <LoadMore query={page} />
      </div>
      {detail &&
        createPortal(
          <ModalShell
            onClose={closePart}
            ariaLabel={t('workshop.parts.detailTitle')}
            maxWidth={wide ? 'max-w-3xl' : 'max-w-none'}
            className={
              wide
                ? 'mx-2 max-h-[92dvh] w-full overflow-y-auto p-4 sm:p-6'
                : 'h-dvh max-h-dvh w-full overflow-y-auto rounded-none border-0 p-4 sm:p-6'
            }
          >
            {detail}
          </ModalShell>,
          document.body,
        )}
    </section>
  )
}
