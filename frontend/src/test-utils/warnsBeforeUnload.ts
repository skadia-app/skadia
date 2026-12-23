/** Whether the browser would ask before it reloads or closes the page. */
export function warnsBeforeUnload() {
  const event = new Event('beforeunload', { cancelable: true })
  window.dispatchEvent(event)
  return event.defaultPrevented
}
