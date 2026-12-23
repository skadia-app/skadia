import { fireEvent, screen, within } from '@testing-library/react'

/** Searches a type or field picker and chooses the entry of that name, else the first that starts with it. */
export function pick(label: string | RegExp, text: string) {
  const input = screen.getByRole('combobox', { name: label })
  fireEvent.focus(input)
  fireEvent.change(input, { target: { value: text } })
  const options = within(screen.getByRole('listbox')).getAllByRole('option')
  const option =
    options.find(item => item.textContent === text || item.textContent?.startsWith(text + ' ·')) ??
    options.find(item => item.textContent?.startsWith(text))
  if (!option) throw new Error(`no option starts with ${text}`)
  fireEvent.click(option)
}
