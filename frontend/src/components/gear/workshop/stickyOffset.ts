/**
 * The height the page's sticky bars cover once stuck, e.g. the app bar and the
 * workshop's tab bar below it. Bars that scroll away do not count.
 */
export function stickyHeaderOffset(document: Document) {
  let offset = 0
  for (const bar of document.querySelectorAll<HTMLElement>(stickyBars)) {
    const style = getComputedStyle(bar)
    if (style.position !== 'sticky' && style.position !== 'fixed') continue
    const top = Number.parseFloat(style.top)
    offset = Math.max(offset, (Number.isFinite(top) ? top : 0) + bar.offsetHeight)
  }
  return offset
}

export const stickyBars = 'header, [data-sticky-bar]'
