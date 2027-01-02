export type Part = 'readiness' | 'hrv' | 'weight' | 'training' | 'recent' | 'open'

/** Where the parts of the dashboard stand in three columns. Parts that are missing are left out by the page. */
export interface Arrangement {
  /** How many columns the latest activity takes. */
  latest: 2 | 3
  /** The column at the side: the third one, or the first one below the picture. */
  side: readonly Part[]
  /** The rows it stands next to: that of the latest activity, the one below, or both. */
  sideRows: 'first' | 'second' | 'both'
  /** Whether the side is so high that the picture may be as well. */
  high: boolean
  /** The row below, with the columns that each part takes. */
  below: readonly (readonly [part: Part, columns: 1 | 2 | 3])[]
}

/** What an account has. */
export interface Content {
  /** A picture or a curve of the latest activity. */
  picture: boolean
  /** How many of readiness and HRV. */
  gauges: 0 | 1 | 2
  weight: boolean
  /** In the last days. */
  training: boolean
  /** How many open tasks are shown. */
  tasks: number
  /** Further activities. */
  recent: boolean
}

/** About how high the parts are, in pixels with the space above them. */
const HEIGHT = { gauge: 185, weight: 80, training: 360, open: 85, task: 49 }

/** From these heights on the side fits next to a low picture, to both rows, and to both with a high picture. */
const FITS = { picture: 330, both: 500, high: 800 }

/**
 * The arrangement for what an account has. Readiness and HRV together share the
 * height of the picture. With less the side stands where its height leaves the
 * smallest gap.
 */
export function arrange({ picture, gauges, weight, training, tasks, recent }: Content): Arrangement {
  const open = tasks > 0
  const week = training ? (['training'] as const) : []
  /** Training and the further activities in the columns that are left. */
  const row = (columns: 2 | 3): Arrangement['below'] => {
    if (!training) return recent ? [['recent', columns]] : []
    if (!recent) return [['training', columns]]
    return [
      ['training', 1],
      ['recent', columns === 3 ? 2 : 1],
    ]
  }

  if (!picture) {
    if (!gauges && !open)
      return { latest: 3, side: [], sideRows: 'both', high: false, below: [...row(3), ['weight', 1]] }
    const side: Part[] = gauges ? ['readiness', 'hrv', 'weight', 'open'] : ['open', 'weight']
    return { latest: 2, side, sideRows: 'both', high: false, below: row(2) }
  }
  if (gauges === 2) {
    return {
      latest: 2,
      side: ['readiness', 'hrv', 'weight'],
      sideRows: 'first',
      high: true,
      below: open ? [...row(2), ['open', 1]] : row(3),
    }
  }

  const height =
    (gauges && HEIGHT.gauge) +
    (weight ? HEIGHT.weight : 0) +
    (training ? HEIGHT.training : 0) +
    (open ? HEIGHT.open + tasks * HEIGHT.task : 0)
  const all = (columns: 2 | 3): Arrangement['below'] => (recent ? [['recent', columns]] : [])
  if (height === 0) return { latest: 3, side: [], sideRows: 'first', high: false, below: all(3) }

  const side: Part[] = gauges ? ['readiness', 'hrv', 'weight', ...week, 'open'] : [...week, 'open', 'weight']
  const high = height >= FITS.high
  // Without further activities there is no second row.
  if (!recent) return { latest: 2, side, sideRows: 'first', high, below: [] }
  if (height < FITS.picture) return { latest: 3, side, sideRows: 'second', high, below: all(2) }
  if (height < FITS.both) return { latest: 2, side, sideRows: 'first', high, below: all(3) }
  return { latest: 2, side, sideRows: 'both', high, below: all(2) }
}
