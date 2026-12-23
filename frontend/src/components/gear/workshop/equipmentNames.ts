import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchGear } from '@/api/gear'
import type { Gear } from '@/api/types'
import { formatLocalDay, partDate } from './dates'
import { nameOf } from './rows'
import type { WorkshopRow } from '@/api/workshop'

/** What can tell two pieces of equipment with the same name apart. */
export interface NamedEquipment {
  id: string
  name: string
  brand?: string | null
  model?: string | null
  purchased_at?: string | null
  created_at?: string
}

const sameName = (name: string) => name.trim().toLocaleLowerCase()

/** Ids of equipment whose name another piece of equipment shares. */
export function duplicateNames(items: readonly Pick<NamedEquipment, 'id' | 'name'>[]) {
  const counts = new Map<string, number>()
  for (const item of items) counts.set(sameName(item.name), (counts.get(sameName(item.name)) ?? 0) + 1)
  return new Set(items.filter(item => (counts.get(sameName(item.name)) ?? 0) > 1).map(item => item.id))
}

/**
 * For each piece of equipment that shares its name, a short detail that sets it apart: its model when the
 * models differ, else its purchase or creation date, else its place in the order it was created.
 */
export function duplicateNameDetails(
  items: readonly NamedEquipment[],
  labels: {
    purchased: (date: string) => string
    created: (date: string) => string
    ordinal: (index: number) => string
  },
): Map<string, string> {
  const groups = new Map<string, NamedEquipment[]>()
  for (const item of items) groups.set(sameName(item.name), [...(groups.get(sameName(item.name)) ?? []), item])
  const details = new Map<string, string>()
  for (const group of groups.values()) {
    if (group.length < 2) continue
    const model = (item: NamedEquipment) => [item.brand, item.model].filter(Boolean).join(' ')
    const date = (item: NamedEquipment) =>
      item.purchased_at ? labels.purchased(item.purchased_at) : item.created_at ? labels.created(item.created_at) : ''
    const ordered = [...group].sort(
      (a, b) => (a.created_at ?? '').localeCompare(b.created_at ?? '') || a.id.localeCompare(b.id),
    )
    const ordinal = (item: NamedEquipment) => labels.ordinal(ordered.indexOf(item) + 1)
    const tellsApart = (detail: (item: NamedEquipment) => string) => {
      const values = group.map(detail)
      return values.every(Boolean) && new Set(values).size === values.length
    }
    const chosen = [model, date].find(tellsApart) ?? ordinal
    for (const item of group) details.set(item.id, chosen(item))
  }
  return details
}

/**
 * Details for equipment with a shared name. Workshop rows carry no dates, so the equipment list is
 * loaded only when two names actually collide.
 */
export function useDuplicateNameDetails(
  items: readonly Pick<NamedEquipment, 'id' | 'name' | 'brand' | 'model'>[],
  known?: readonly Pick<NamedEquipment, 'id' | 'purchased_at' | 'created_at'>[],
): ReadonlyMap<string, string> {
  const { t, i18n } = useTranslation()
  const duplicates = duplicateNames(items)
  const { data } = useQuery({
    queryKey: ['gear'],
    queryFn: () => fetchGear(undefined),
    enabled: duplicates.size > 0 && !known,
  })
  if (!duplicates.size) return new Map()
  const gear = new Map<string, Pick<NamedEquipment, 'purchased_at' | 'created_at'>>(
    (known ?? data ?? ([] as Gear[])).map(item => [item.id, item]),
  )
  // A purchase date is a calendar day; a creation time is an instant shown in local time.
  const day = (value: string) =>
    formatLocalDay(value, i18n.language) ??
    (Number.isFinite(Date.parse(value)) ? partDate(value, undefined, i18n.language) : value)
  return duplicateNameDetails(
    items.map(item => {
      const stored = gear.get(item.id)
      return { ...item, purchased_at: stored?.purchased_at, created_at: stored?.created_at }
    }),
    {
      purchased: date => t('workshop.names.purchased', { date: day(date) }),
      created: date => t('workshop.names.created', { date: day(date) }),
      ordinal: index => t('workshop.names.ordinal', { index }),
    },
  )
}

type NamedRow = Pick<WorkshopRow, 'target' | 'name'> & Partial<Pick<WorkshopRow, 'number' | 'brand' | 'model'>>

/** The details that tell the equipment among the rows apart, by its id. */
export function useGearNameDetails(rows: readonly NamedRow[]) {
  return useDuplicateNameDetails(
    rows
      .filter(row => row.target.kind === 'gear')
      .map(row => ({ id: row.target.id, name: row.name, brand: row.brand, model: row.model })),
  )
}

/** Names a row; equipment of the same name is told apart, e.g. two commuter bikes by their purchase dates. */
export function useRowNames(rows: readonly NamedRow[]) {
  const details = useGearNameDetails(rows)
  return (row: NamedRow) => {
    const detail = row.target.kind === 'gear' ? details.get(row.target.id) : undefined
    return detail ? `${nameOf(row)} · ${detail}` : nameOf(row)
  }
}
