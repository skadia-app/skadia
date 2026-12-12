import { expect } from 'vitest'

/**
 * A name that contains markup. Shown in a popup or tooltip, it must appear as
 * this literal text and create no image, link or bold element.
 */
export const MARKUP_NAME = '<img src="https://img.example.test/pixel"><a href="https://example.test">x</a><b>bold</b>'

/** Parses `html` the way the browser does for a popup or tooltip body. */
export function parseHtml(html: string): HTMLElement {
  const root = document.createElement('div')
  root.innerHTML = html
  return root
}

/**
 * Asserts that `html` shows `MARKUP_NAME` (or `text`, when the view derives
 * its label from the name) as text: no image or link element exists, no bold
 * element holds the name's inner text, and the full text is visible.
 */
export function expectMarkupNameAsText(html: string, text: string = MARKUP_NAME): void {
  const root = parseHtml(html)
  expect(root.querySelector('img')).toBeNull()
  expect(root.querySelector('a')).toBeNull()
  expect([...root.querySelectorAll('b')].some(b => b.textContent === 'bold')).toBe(false)
  expect(root.textContent).toContain(text)
}
