import { useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import type { WorkshopQuery } from '@/api/workshop'
import { isWorkshopDay, workshopDay } from './dates'

export const workshopPresets = ['all', 'last30', 'thisYear', 'lastYear', 'custom'] as const
export type WorkshopPreset = (typeof workshopPresets)[number]

type WorkshopDates = Pick<WorkshopQuery, 'from' | 'through'>
type WorkshopRangeQuery = Pick<WorkshopQuery, 'from' | 'through' | 'asOf' | 'activity'>

export function validWorkshopDates(from: string | undefined, through: string | undefined): boolean {
  return !!from && !!through && isWorkshopDay(from) && isWorkshopDay(through) && from <= through
}

function datesFor(preset: WorkshopPreset, today: string): WorkshopDates {
  const year = Number(today.slice(0, 4))
  switch (preset) {
    case 'last30': {
      const start = new Date(`${today}T00:00:00Z`)
      start.setUTCDate(start.getUTCDate() - 29)
      return { from: start.toISOString().slice(0, 10), through: today }
    }
    case 'thisYear':
      return { from: `${year}-01-01`, through: `${year}-12-31` }
    case 'lastYear':
      return { from: `${year - 1}-01-01`, through: `${year - 1}-12-31` }
    default:
      return {}
  }
}

function validAsOf(value: string, today: string, now: Date): boolean {
  if (isWorkshopDay(value)) return value <= today
  return (
    /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$/.test(value) &&
    isWorkshopDay(value.slice(0, 10)) &&
    Date.parse(value) <= now.getTime()
  )
}

function readSelection(params: URLSearchParams, today: string) {
  const from = params.get('from') || undefined
  const through = params.get('through') || undefined
  const period = workshopPresets.find(preset => preset === params.get('period'))
  const preset = period ?? (from || through ? 'custom' : 'all')
  return {
    preset,
    ...(preset === 'custom' ? { from, through } : datesFor(preset, today)),
    asOf: params.get('asOf') || undefined,
    activity: params.get('activity') || undefined,
  }
}

export function workshopLocation(search: URLSearchParams | string, edits: Record<string, string | null>) {
  const next = new URLSearchParams(search)
  for (const [key, value] of Object.entries(edits)) {
    if (value) next.set(key, value)
    else next.delete(key)
  }
  return next
}

/** A single addressable selection shared by equipment, related parts and their evidence. */
export function useWorkshopSelection(zone = 'UTC', now = new Date()) {
  const [params, setParams] = useSearchParams()
  const today = workshopDay(zone, now)
  const selection = readSelection(params, today)
  const rangeValid = selection.preset === 'all' || validWorkshopDates(selection.from, selection.through)
  const asOfValid = !selection.asOf || validAsOf(selection.asOf, today, now)
  const historical = !!selection.activity || (!!selection.asOf && selection.asOf !== today)
  const range: WorkshopRangeQuery = {
    from: rangeValid ? selection.from : undefined,
    through: rangeValid ? selection.through : undefined,
    // Activity links address the precise instant and take precedence over a stale date parameter.
    activity: selection.activity,
    asOf: asOfValid && !selection.activity ? selection.asOf : undefined,
  }

  function setRange(preset: WorkshopPreset, from?: string, through?: string) {
    if (preset === 'custom' && !validWorkshopDates(from, through)) return
    setParams(
      workshopLocation(params, {
        period: preset === 'all' || preset === 'custom' ? null : preset,
        from: preset === 'custom' && from ? from : null,
        through: preset === 'custom' && through ? through : null,
      }),
      { preventScrollReset: true },
    )
  }

  function setAsOf(asOf?: string) {
    if (asOf && !validAsOf(asOf, today, now)) return
    setParams(workshopLocation(params, { asOf: asOf || null, activity: null }), { preventScrollReset: true })
  }

  return { selection, today, range, rangeValid, asOfValid, historical, setRange, setAsOf }
}

export type WorkshopSelection = ReturnType<typeof useWorkshopSelection>

/**
 * The page's selection for one part, with a reference day of its own: a day chosen in the part's history shows the part
 * at that day and leaves the page around it, and the next opened part, as they are.
 */
export function usePartSelection(page: WorkshopSelection, partId: string) {
  const [chosen, setChosen] = useState<{ partId: string; at: string }>()
  const at = chosen?.partId === partId ? chosen.at : undefined
  const setAsOf = (asOf?: string) => {
    if (!asOf) setChosen(undefined)
    else if (validAsOf(asOf, page.today, new Date())) setChosen({ partId, at: asOf })
  }
  const selection: WorkshopSelection = at
    ? {
        ...page,
        selection: { ...page.selection, asOf: at, activity: undefined },
        range: { ...page.range, asOf: at, activity: undefined },
        asOfValid: true,
        historical: true,
        setAsOf,
      }
    : { ...page, setAsOf }
  return { selection, day: at }
}
