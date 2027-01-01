import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ArrowDown, ArrowUp } from 'lucide-react'
import { type MapSearchTarget, type PassageCounts, type PassageOptions } from '@/api/mapSearch'
import { fmtNumber } from '@/lib/format'
import type { PassageControl } from './controls'

export interface PassageState extends PassageOptions {
  active: boolean
  controls: PassageControl[]
}

const initial: PassageState = { active: false, controls: [], direction: 'forward', sort: 'date', order: 'desc' }

export function usePassageSearch(restore: PassageState | undefined, active: boolean) {
  const [state, setState] = useState(restore ?? { ...initial, active })
  const { controls, direction, sort, order } = state
  const target: MapSearchTarget | null = state.active
    ? {
        mode: 'passages',
        controls: controls.map(({ center, radiusM }) => ({ center, radius_m: radiusM })),
        direction,
        sort,
        order,
      }
    : null
  return {
    state,
    target,
    update: (patch: Partial<PassageState>) => setState(current => ({ ...current, ...patch })),
  }
}

const action =
  'min-h-8 pointer-coarse:min-h-11 cursor-pointer rounded-lg px-2 py-1 focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT'
const choice =
  action + ' flex-1 aria-pressed:bg-accent-DEFAULT/15 aria-pressed:text-accent-DEFAULT hover:bg-accent-DEFAULT/10'
const group = 'flex rounded-lg bg-neutral-100 dark:bg-neutral-800 p-0.5'

export function SearchMode({ active, choose }: { active: boolean; choose: (active: boolean) => void }) {
  const { t } = useTranslation()
  return (
    <div className={group}>
      <button type="button" className={choice} aria-pressed={!active} onClick={() => choose(false)}>
        {t('map.tourSearch.passages.area')}
      </button>
      <button type="button" className={choice} aria-pressed={active} onClick={() => choose(true)}>
        {t('map.tourSearch.passages.between')}
      </button>
    </div>
  )
}

interface OrderingProps extends Pick<ReturnType<typeof usePassageSearch>, 'state' | 'update'> {
  counts?: PassageCounts
}

function DirectionCount({ count }: { count: number }) {
  const { t } = useTranslation()
  const number = fmtNumber(count)
  return (
    <span className="font-semibold" title={t('map.tourSearch.passages.count', { count, number })}>
      {number}
    </span>
  )
}

export function PassageOrdering({ state, update, counts }: OrderingProps) {
  const { t } = useTranslation()
  const { sort, order, direction } = state
  const Order = order === 'asc' ? ArrowUp : ArrowDown
  const reverse = t(order === 'asc' ? 'map.tourSearch.passages.descending' : 'map.tourSearch.passages.ascending')
  return (
    <div className="flex flex-wrap items-center justify-between gap-1">
      <div className={group + ' tabular-nums'}>
        {(['forward', 'reverse'] as const).map(value => (
          <button
            type="button"
            key={value}
            className={choice + ' whitespace-nowrap'}
            aria-pressed={direction === value}
            onClick={() => update({ direction: value })}
          >
            <span>{t('map.tourSearch.passages.' + value)}</span> {counts && <DirectionCount count={counts[value]} />}
          </button>
        ))}
      </div>
      <div className="flex items-center gap-1">
        <select
          className={action + ' bg-neutral-100 dark:bg-neutral-800'}
          aria-label={t('map.tourSearch.passages.sort')}
          value={sort}
          onChange={event => {
            const field = event.target.value as PassageOptions['sort']
            update({ sort: field, order: field === 'date' ? 'desc' : 'asc' })
          }}
        >
          <option value="date">{t('map.tourSearch.passages.date')}</option>
          <option value="duration">{t('map.tourSearch.results.duration')}</option>
          <option value="distance">{t('map.tourSearch.results.distance')}</option>
        </select>
        <button
          type="button"
          aria-label={reverse}
          title={reverse}
          className={action + ' hover:bg-neutral-100 dark:hover:bg-neutral-800'}
          onClick={() => update({ order: order === 'asc' ? 'desc' : 'asc' })}
        >
          <Order size={16} aria-hidden />
        </button>
      </div>
    </div>
  )
}
