interface Props {
  poiType?: string
  variant: 'activity' | 'multisport'
}

const mountain = <path strokeLinecap="round" strokeLinejoin="round" d="M3 20l6.5-11L13 15l4-6 4 11H3z" />

export default function StopPoiIcon({ poiType, variant }: Props) {
  // Multisport keeps its smaller set of icons; the other types use the pin.
  const shape = poiType
    ? (commonPoiShape(poiType) ?? (variant === 'activity' ? activityPoiShape(poiType) : null))
    : null
  return (
    <svg
      className="w-4 h-4 shrink-0 text-neutral-500 dark:text-neutral-400"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={2}
    >
      {shape ?? (
        <>
          <path
            strokeLinecap="round"
            strokeLinejoin="round"
            d="M12 2C8.13 2 5 5.13 5 9c0 5.25 7 13 7 13s7-7.75 7-13c0-3.87-3.13-7-7-7z"
          />
          <circle cx="12" cy="9" r="2.5" />
        </>
      )}
    </svg>
  )
}

function commonPoiShape(poiType: string) {
  if (['restaurant', 'fast_food', 'food_court'].includes(poiType)) {
    return (
      <>
        <path strokeLinecap="round" strokeLinejoin="round" d="M3 2l4 4-4 4" />
        <path strokeLinecap="round" strokeLinejoin="round" d="M5 6h16" />
        <path strokeLinecap="round" strokeLinejoin="round" d="M21 2l-7 7" />
        <path strokeLinecap="round" strokeLinejoin="round" d="M14 9l-7 7 7 7 7-7" />
      </>
    )
  }
  if (['cafe', 'biergarten'].includes(poiType)) {
    return (
      <>
        <path strokeLinecap="round" strokeLinejoin="round" d="M17 8h1a4 4 0 0 1 0 8h-1" />
        <path strokeLinecap="round" strokeLinejoin="round" d="M3 8h14v9a4 4 0 0 1-4 4H7a4 4 0 0 1-4-4V8z" />
        <line x1="6" y1="2" x2="6" y2="4" />
        <line x1="10" y1="2" x2="10" y2="4" />
        <line x1="14" y1="2" x2="14" y2="4" />
      </>
    )
  }
  if (['bar', 'pub'].includes(poiType)) {
    return <path strokeLinecap="round" strokeLinejoin="round" d="M8 22h8M12 11v11M5 2h14l-2 7a5 5 0 0 1-10 0L5 2z" />
  }
  if (poiType === 'ice_cream') {
    return (
      <>
        <path strokeLinecap="round" strokeLinejoin="round" d="M12 22l4-8H8l4 8z" />
        <circle cx="12" cy="10" r="4" />
      </>
    )
  }
  if (['alpine_hut', 'wilderness_hut'].includes(poiType)) {
    return mountain
  }
  if (['guest_house', 'hostel', 'hotel'].includes(poiType)) {
    return (
      <path
        strokeLinecap="round"
        strokeLinejoin="round"
        d="M3 7v11M3 11h18M21 7v11M7 11V7a2 2 0 0 1 2-2h6a2 2 0 0 1 2 2v4"
      />
    )
  }
  if (['kiosk', 'bakery', 'butcher'].includes(poiType)) {
    return (
      <>
        <path strokeLinecap="round" strokeLinejoin="round" d="M6 2L3 6v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2V6l-3-4z" />
        <line x1="3" y1="6" x2="21" y2="6" />
        <path strokeLinecap="round" strokeLinejoin="round" d="M16 10a4 4 0 0 1-8 0" />
      </>
    )
  }
  return null
}

function activityPoiShape(poiType: string) {
  if (['peak', 'summit', 'saddle', 'mountain_pass'].includes(poiType)) {
    return mountain
  }
  if (['viewpoint', 'observation_tower'].includes(poiType)) {
    return (
      <>
        <path strokeLinecap="round" strokeLinejoin="round" d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z" />
        <circle cx="12" cy="12" r="3" />
      </>
    )
  }
  if (
    [
      'waterfall',
      'hot_spring',
      'cross',
      'church',
      'monastery',
      'cave_entrance',
      'beach',
      'swimming_area',
      'cemetery',
    ].includes(poiType)
  ) {
    return (
      <polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26" />
    )
  }
  if (poiType === 'shelter') {
    return <path strokeLinecap="round" strokeLinejoin="round" d="M3 21h18M5 21V7l7-4 7 4v14" />
  }
  if (['drinking_water', 'spring'].includes(poiType)) {
    return <path strokeLinecap="round" strokeLinejoin="round" d="M12 2.69l5.66 5.66a8 8 0 11-11.31 0z" />
  }
  if (['camp_site', 'picnic_site', 'bbq', 'firepit'].includes(poiType)) {
    return <path strokeLinecap="round" strokeLinejoin="round" d="M12 2L2 22h20L12 2zM12 18v-4" />
  }
  if (['supermarket', 'convenience', 'outdoor', 'sports', 'bicycle'].includes(poiType)) {
    return (
      <path
        strokeLinecap="round"
        strokeLinejoin="round"
        d="M6 2L3 6v14a2 2 0 002 2h14a2 2 0 002-2V6l-3-4zM3 6h18M16 10a4 4 0 01-8 0"
      />
    )
  }
  if (['bus_stop', 'station', 'ferry_terminal'].includes(poiType)) {
    return (
      <path
        strokeLinecap="round"
        strokeLinejoin="round"
        d="M8 6v6M16 6v6M2 12h20M6 18h12a2 2 0 002-2V6a2 2 0 00-2-2H6a2 2 0 00-2 2v10a2 2 0 002 2zM6 18v2M18 18v2"
      />
    )
  }
  return null
}
