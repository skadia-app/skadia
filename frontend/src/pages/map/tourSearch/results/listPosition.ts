import type { ListAnchor } from './useSearchPages'

// Only rows are children of this element. A binary search avoids walking all
// previously loaded pages on each scroll event.
export function readAnchor(list: HTMLElement): ListAnchor | null {
  const rows = list.querySelector('[data-outings]')?.children
  if (!rows) return null
  const { top, bottom } = list.getBoundingClientRect()
  let low = 0,
    high = rows.length
  while (low < high) {
    const mid = Math.floor((low + high) / 2)
    if (rows[mid].getBoundingClientRect().bottom <= top) low = mid + 1
    else high = mid
  }
  const row = rows.item(low)
  const id = row?.getAttribute('data-outing')
  if (!row || !id) return null
  const offset = row.getBoundingClientRect().top - top
  return top + offset < bottom ? { id, offset } : null
}

export function outingRow(list: HTMLElement | null, id: string) {
  if (!list) return
  for (const row of list.querySelectorAll<HTMLButtonElement>('[data-outing]')) {
    if (row.dataset.outing === id) return row
  }
}

export function restoreAnchor(list: HTMLElement, anchor: ListAnchor | null) {
  list.style.paddingBottom = ''
  if (!anchor) return
  const row = outingRow(list, anchor.id)
  if (!row) return
  const target = list.scrollTop + row.getBoundingClientRect().top - list.getBoundingClientRect().top - anchor.offset
  // At the end of the anchor page there may be too few rows below it until
  // the user requests older trips. Reserve just the missing scroll range.
  const space = target + list.clientHeight - list.scrollHeight
  if (space > 0) list.style.paddingBottom = `${Math.ceil(space)}px`
  list.scrollTop = target
}
