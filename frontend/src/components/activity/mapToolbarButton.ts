const MAP_TOOLBAR_BUTTON_BASE =
  'flex items-center justify-center w-8 h-8 rounded-lg bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm shadow-md cursor-pointer transition-colors'
const MAP_TOOLBAR_BUTTON_ACTIVE =
  'text-neutral-600 dark:text-neutral-300 hover:bg-white dark:hover:bg-neutral-700 hover:text-neutral-900 dark:hover:text-neutral-100'
const MAP_TOOLBAR_BUTTON_DIMMED =
  'text-neutral-400 dark:text-neutral-600 hover:bg-white dark:hover:bg-neutral-700 hover:text-neutral-900 dark:hover:text-neutral-100'

/** Classes of a round toolbar button on an activity map; `active` false renders it dimmed (layer hidden). */
export function mapToolbarButtonClass(active = true): string {
  return `${MAP_TOOLBAR_BUTTON_BASE} ${active ? MAP_TOOLBAR_BUTTON_ACTIVE : MAP_TOOLBAR_BUTTON_DIMMED}`
}
