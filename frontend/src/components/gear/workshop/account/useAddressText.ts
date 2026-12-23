import { useState } from 'react'

/**
 * The text of a field whose value also lives in the address. The router can deliver an address later than the
 * next keystroke, so an address the field itself asked for never overwrites what was typed since. Any other
 * address, such as one after going back, replaces the text.
 */
export function useAddressText(address: string, write: (text: string) => void) {
  const [state, setState] = useState({ text: address, address, sent: [] as string[] })
  if (state.address !== address) {
    const own = state.sent.lastIndexOf(address)
    setState({ text: own < 0 ? address : state.text, address, sent: own < 0 ? [] : state.sent.slice(own + 1) })
  }
  return [
    state.text,
    (text: string) => {
      setState(current => ({ ...current, text, sent: [...current.sent, text] }))
      write(text)
    },
  ] as const
}
