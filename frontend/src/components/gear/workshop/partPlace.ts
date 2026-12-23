import { partStatusLabels } from './partPresentation'

/** Where parts are: the choices offered above the list. */
export const placeChips = ['all', 'mounted', 'available', 'unknown', 'retired'] as const
/** Narrows the free parts. */
export const freePlaces = ['new', 'stored'] as const
export type PartPlace = (typeof placeChips)[number] | (typeof freePlaces)[number]

export const placeLabels: Record<PartPlace, string> = {
  all: 'gearPages.status.all',
  available: 'workshop.parts.status.available',
  mounted: partStatusLabels.mounted,
  stored: 'workshop.parts.places.stored',
  new: partStatusLabels.new,
  retired: 'workshop.parts.places.archive',
  unknown: 'workshop.review.unproven.place',
}

/** Reads the place of an address; anything unknown shows all parts. */
export function partPlace(value: string | null): PartPlace {
  return value && Object.hasOwn(placeLabels, value) ? (value as PartPlace) : 'all'
}
