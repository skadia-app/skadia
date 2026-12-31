// Keyboard and assistive activations have no pointer click count.
export function isKeyboardActivation(event: { detail: number }) {
  return event.detail === 0
}
