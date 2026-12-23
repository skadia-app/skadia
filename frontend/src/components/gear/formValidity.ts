/** Shows a field wherever it is: the closed sections around it open and it takes the focus. */
export function revealField(element: HTMLElement) {
  for (let parent = element.closest('details'); parent; parent = parent.parentElement?.closest('details') ?? null)
    parent.open = true
  element.focus()
}

/**
 * Whether a field below the element cannot be sent as it is, e.g. text that is no number. The first one is shown with
 * the reason. The browser alone gives up silently when such a field is in a closed section.
 */
export function reportInvalidField(container: HTMLElement | null): boolean {
  const field = container?.querySelector<HTMLInputElement>(':invalid:not(fieldset, form)')
  if (!field) return false
  revealField(field)
  field.reportValidity()
  return true
}
