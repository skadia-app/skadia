export type Part = 'readiness' | 'hrv' | 'weight' | 'training' | 'recent' | 'open'

/** Where the parts of the dashboard stand in three columns. Parts that are missing are left out by the page. */
export interface Arrangement {
  /** How many columns the latest activity takes. */
  latest: 2 | 3
  /** The third column, next to the latest activity. */
  side: readonly Part[]
  /** Whether the third column goes on next to the row below. */
  sideGoesOn: boolean
  /** The row below, with the columns that each part takes. */
  below: readonly (readonly [part: Part, columns: 1 | 2 | 3])[]
}

/**
 * The arrangement for what an account has: a picture or a curve of the latest
 * activity, readiness or HRV, something open, and further activities.
 */
export function arrange({
  picture,
  health,
  open,
  recent,
}: {
  picture: boolean
  health: boolean
  open: boolean
  recent: boolean
}): Arrangement {
  if (picture && !health) {
    return { latest: 2, side: ['training', 'open', 'weight'], sideGoesOn: true, below: recent ? [['recent', 2]] : [] }
  }
  if (picture) {
    return {
      latest: 2,
      side: ['readiness', 'hrv', 'weight'],
      sideGoesOn: false,
      below: [
        ...(recent
          ? ([
              ['training', 1],
              ['recent', open ? 1 : 2],
            ] as const)
          : ([['training', open ? 2 : 3]] as const)),
        ...(open ? ([['open', 1]] as const) : []),
      ],
    }
  }
  if (health || open) {
    return {
      latest: 2,
      side: health ? ['readiness', 'hrv', 'weight', 'open'] : ['open', 'weight'],
      sideGoesOn: true,
      below: recent
        ? [
            ['training', 1],
            ['recent', 1],
          ]
        : [['training', 2]],
    }
  }
  return {
    latest: 3,
    side: [],
    sideGoesOn: false,
    below: [
      ...(recent
        ? ([
            ['training', 1],
            ['recent', 2],
          ] as const)
        : ([['training', 3]] as const)),
      ['weight', 1],
    ],
  }
}
