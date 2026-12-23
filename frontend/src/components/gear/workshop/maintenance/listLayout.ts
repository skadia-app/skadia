/** The columns of a care list: what it is about, its state, and the actions. */
export const listGrid = 'md:grid md:grid-cols-[minmax(0,1fr)_minmax(0,1.5fr)_auto] md:gap-x-3'
/** Every row shares the columns of the whole list, so that its parts start at one line in all sections. */
export const listColumns = 'md:col-span-full md:grid md:grid-cols-subgrid'
export const rowClass = `grid min-w-0 gap-3 rounded-sm py-3 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT ${listColumns}`
export const rowActionsClass = 'flex flex-wrap items-start gap-2 md:justify-end'
