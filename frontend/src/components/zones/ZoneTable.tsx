/**
 * ZoneTable — editable table of training zones.
 *
 * Columns: Zone Name | Lower Bound | Upper Bound
 * - Lower bounds auto-compute from previous zone's upper bound
 * - Upper bounds are directly editable and taken over while they are typed
 * - The last zone is open upwards (shows "max")
 * - Zone names are editable text inputs
 * - Add / Remove zone buttons
 * - A bound that cannot be saved is marked at its field (zoneErrors)
 */

import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { speedFromDisplayValue, speedToDisplayValue, type UnitSystem } from '@/lib/units'
import { fmtNumber } from '@/lib/format'

export interface ZoneRow {
  name: string
  high: number
}

/** Stored upper bound of the last zone, which is open upwards. */
export const OPEN_ZONE_HIGH = 9999

/** Why an upper bound cannot be saved, and the value it has to stay above or below. */
export interface ZoneError {
  key: 'orderError' | 'limitError'
  value: number
}

/**
 * Per zone what is wrong with its upper bound: the bounds ascend, are not
 * negative and stay below the value that stands for the open zone. The first
 * bound may be 0, as devices report it for a zone without a range. The last
 * zone is open and never wrong.
 */
export function zoneErrors(rows: readonly ZoneRow[]): (ZoneError | null)[] {
  return rows.map((row, i): ZoneError | null => {
    if (i === rows.length - 1) return null
    if (row.high >= OPEN_ZONE_HIGH) return { key: 'limitError', value: OPEN_ZONE_HIGH }
    if (i === 0) return row.high >= 0 ? null : { key: 'orderError', value: 0 }
    const below = Math.max(0, rows[i - 1].high)
    return row.high > below ? null : { key: 'orderError', value: below }
  })
}

interface ZoneTableProps {
  rows: ZoneRow[]
  onChange: (rows: ZoneRow[]) => void
  /** Unit label shown in column header, e.g. "bpm", "W", "km/h", "mph" */
  unit: string
  unitSystem?: UnitSystem
  /** Whether to convert m/s speed-zone values into the display speed unit */
  convertMpsToKmh?: boolean
  disabled?: boolean
}

function roundDisplaySpeed(value: number): number {
  return Math.round(value * 10) / 10
}

function resolveSpeedUnitSystem(unitSystem: UnitSystem | undefined, unit: string): UnitSystem {
  return unitSystem ?? (unit === 'mph' ? 'imperial' : 'metric')
}

function toDisplay(value: number, convertMpsToSpeed: boolean, unitSystem: UnitSystem): number {
  if (!convertMpsToSpeed) return value
  return roundDisplaySpeed(speedToDisplayValue(value, unitSystem))
}

function fromDisplay(value: number, convertMpsToSpeed: boolean, unitSystem: UnitSystem): number {
  if (!convertMpsToSpeed) return value
  const metersPerSecond = speedFromDisplayValue(value, unitSystem)
  return Math.round(metersPerSecond * 1000) / 1000
}

export default function ZoneTable({
  rows,
  onChange,
  unit,
  unitSystem,
  convertMpsToKmh = false,
  disabled = false,
}: ZoneTableProps) {
  const idPrefix = useId()
  const { t } = useTranslation()
  const speedUnits = resolveSpeedUnitSystem(unitSystem, unit)

  // The field being typed in keeps its text; `before` is the bound it had.
  const [typing, setTyping] = useState<{ index: number; text: string; before: number } | null>(null)
  const errors = zoneErrors(rows)

  function updateName(index: number, name: string) {
    const next = rows.map((r, i) => (i === index ? { ...r, name } : r))
    onChange(next)
  }

  // Taken over while typing, so that the mark and the save button are current
  // before the next click lands.
  function typeHigh(index: number, text: string) {
    const before = typing?.index === index ? typing.before : rows[index].high
    setTyping({ index, text, before })
    const parsed = parseFloat(text)
    // An emptied or unreadable field, or the shown value again, keeps the bound it had.
    const unchanged = Number.isNaN(parsed) || parsed === toDisplay(before, convertMpsToKmh, speedUnits)
    const high = unchanged ? before : fromDisplay(parsed, convertMpsToKmh, speedUnits)
    if (high !== rows[index].high) onChange(rows.map((r, i) => (i === index ? { ...r, high } : r)))
  }

  // The open zone at the end gets a bound, the new zone becomes the open one.
  function addZone() {
    const bounded = rows.slice(0, -1)
    const below = bounded.length > 0 ? bounded[bounded.length - 1].high : 0
    const high = fromDisplay(
      toDisplay(below, convertMpsToKmh, speedUnits) + (convertMpsToKmh ? 1 : 10),
      convertMpsToKmh,
      speedUnits,
    )
    onChange([
      ...bounded,
      ...rows.slice(-1).map(r => ({ ...r, high })),
      { name: t('activityTables.zoneTable.defaultName', { number: rows.length + 1 }), high: OPEN_ZONE_HIGH },
    ])
  }

  function removeZone(index: number) {
    if (rows.length <= 2) return // minimum 2 zones
    onChange(rows.filter((_, i) => i !== index))
  }

  /** A stored bound as shown. */
  function formatBound(value: number): string {
    const bound = toDisplay(value, convertMpsToKmh, speedUnits)
    return convertMpsToKmh ? fmtNumber(bound, 1) : String(bound)
  }

  function getLow(index: number): string {
    if (index === 0) return '0'
    const prev = toDisplay(rows[index - 1].high, convertMpsToKmh, speedUnits)
    return convertMpsToKmh ? fmtNumber(roundDisplaySpeed(prev + 0.1), 1) : String(Math.floor(prev) + 1)
  }

  return (
    <div className="space-y-2">
      <table className="w-full text-sm">
        <thead>
          <tr className="text-left text-neutral-500 dark:text-neutral-400 border-b border-neutral-200 dark:border-neutral-700">
            <th className="pb-2 font-medium w-32">{t('activityTables.zoneTable.name')}</th>
            <th className="pb-2 font-medium w-28 text-right">
              {t('activityTables.zoneTable.low')} ({unit})
            </th>
            <th className="pb-2 font-medium w-28 text-right">
              {t('activityTables.zoneTable.high')} ({unit})
            </th>
            <th className="pb-2 w-8" />
          </tr>
        </thead>
        <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800">
          {rows.map((row, i) => {
            const isLast = i === rows.length - 1
            const displayHigh = toDisplay(row.high, convertMpsToKmh, speedUnits)
            const error = errors[i]
            const errorId = `${idPrefix}-error-${i}`

            return (
              <tr key={`${idPrefix}-${i}`}>
                <td className="py-1.5 pr-2">
                  <input
                    type="text"
                    value={row.name}
                    onChange={e => updateName(i, e.target.value)}
                    disabled={disabled}
                    className="w-full rounded border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-neutral-900 dark:text-neutral-100 disabled:opacity-50"
                    aria-label={t('activityTables.zoneTable.nameAria', { number: i + 1 })}
                  />
                </td>
                <td className="py-1.5 pr-2 text-right text-neutral-500 dark:text-neutral-400 tabular-nums">
                  {getLow(i)}
                </td>
                <td className="py-1.5 pr-2 text-right">
                  {isLast ? (
                    <span className="text-neutral-400 dark:text-neutral-500 tabular-nums">
                      {t('activityTables.zoneTable.max')}
                    </span>
                  ) : (
                    <>
                      <input
                        type="number"
                        value={typing?.index === i ? typing.text : displayHigh}
                        step={convertMpsToKmh ? 0.1 : 1}
                        min={0}
                        onChange={e => typeHigh(i, e.target.value)}
                        onBlur={() => setTyping(null)}
                        onKeyDown={e => {
                          if (e.key === 'Enter') setTyping(null)
                        }}
                        disabled={disabled}
                        className={`w-24 rounded border bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-right text-neutral-900 dark:text-neutral-100 tabular-nums disabled:opacity-50 ${
                          error ? 'border-red-500 dark:border-red-500' : 'border-neutral-200 dark:border-neutral-700'
                        }`}
                        aria-label={t('activityTables.zoneTable.upperBoundAria', { number: i + 1 })}
                        aria-invalid={error ? true : undefined}
                        aria-describedby={error ? errorId : undefined}
                      />
                      {error && (
                        <p id={errorId} className="mt-1 text-xs text-red-600 dark:text-red-400">
                          {t(`activityTables.zoneTable.${error.key}`, { value: formatBound(error.value) })}
                        </p>
                      )}
                    </>
                  )}
                </td>
                <td className="py-1.5 text-right">
                  <button
                    type="button"
                    onClick={() => removeZone(i)}
                    disabled={disabled || rows.length <= 2}
                    className="cursor-pointer text-neutral-400 hover:text-red-500 disabled:cursor-not-allowed disabled:opacity-40 disabled:hover:text-neutral-400 transition-colors text-xs leading-none p-1.5"
                    aria-label={t('activityTables.zoneTable.removeAria', { number: i + 1 })}
                    title={t('activityTables.zoneTable.removeTitle')}
                  >
                    ✕
                  </button>
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>

      <button
        type="button"
        onClick={addZone}
        disabled={disabled || rows.length >= 10}
        className="text-xs text-accent-DEFAULT hover:text-accent-600 disabled:opacity-40 disabled:cursor-not-allowed transition-colors"
      >
        {t('activityTables.zoneTable.add')}
      </button>
    </div>
  )
}
