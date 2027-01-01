import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { focusedTextField, focusForDictation, insertDictated, isDictatedInput } from './textField'

beforeEach(() => {
  document.body.innerHTML = ''
})
afterEach(() => {
  Reflect.deleteProperty(document, 'execCommand')
})

function add<T extends HTMLElement>(html: string): T {
  document.body.insertAdjacentHTML('beforeend', html)
  return document.body.lastElementChild as T
}

describe('the field for dictation', () => {
  it.each(['<input>', '<input type="search">', '<textarea></textarea>', '<input type="text" inputmode="search">'])(
    'is %s',
    html => {
      const field = add(html)
      field.focus()
      expect(focusedTextField()).toBe(field)
    },
  )

  it.each([
    '<input type="password">',
    '<input type="email">',
    '<input type="url">',
    '<input type="number">',
    '<input type="date">',
    '<input type="checkbox">',
    '<input inputmode="decimal">',
    '<input inputmode="url">',
    '<input readonly>',
    '<textarea readonly></textarea>',
    '<input data-dictation="off">',
    '<button>x</button>',
  ])('is not %s', html => {
    add(html).focus()
    expect(focusedTextField()).toBeNull()
  })

  it('is the outermost editable area', () => {
    const area = add('<div contenteditable="true"><p tabindex="0">Text</p></div>')
    area.querySelector('p')?.focus()
    expect(focusedTextField()).toBe(area)
  })

  it('is nothing without focus', () => {
    add('<input>')
    expect(focusedTextField()).toBeNull()
  })
})

/** `|` marks the caret, two of them a selection. */
function textarea(content: string, maxLength?: number): HTMLTextAreaElement {
  const field = add<HTMLTextAreaElement>('<textarea></textarea>')
  const [before, selected, after] = content.split('|')
  field.value = content.replaceAll('|', '')
  const end = before.length + (after === undefined ? 0 : selected.length)
  field.setSelectionRange(before.length, end)
  if (maxLength !== undefined) field.maxLength = maxLength
  return field
}

describe('inserting', () => {
  it.each([
    ['|', 'Hallo.', 'Hallo.'],
    ['Abend|', 'Runde', 'Abend Runde'],
    ['Abend |', 'Runde', 'Abend Runde'],
    ['Abend\n|', 'Runde', 'Abend\nRunde'],
    ['Abend|', ', dann', 'Abend, dann'],
    ['(|)', 'nass', '(nass)'],
    ['Sie sagt „|', 'ja', 'Sie sagt „ja'],
    ['She says “|', 'yes', 'She says “yes'],
    ['Sie sagt „ja“|', 'und', 'Sie sagt „ja“ und'],
    ['Il dit «|', 'oui', 'Il dit «oui'],
    ['Il dit « oui »|', 'et', 'Il dit « oui » et'],
    ['»Ja« und »|', 'nein', '»Ja« und »nein'],
    ['von| nach', 'Nord', 'von Nord nach'],
    ['von |nach', 'Nord', 'von Nord nach'],
    ['Ende|.', 'gut', 'Ende gut.'],
    ['ein |altes| Wort', 'neues', 'ein neues Wort'],
  ])('into %j', (content, text, expected) => {
    const field = textarea(content)
    expect(insertDictated(field, text, true)).toBe('')
    expect(field.value).toBe(expected)
  })

  it('leaves a later selection of the user alone', () => {
    const field = textarea('ein |altes| Wort')
    insertDictated(field, 'neues', false)
    expect(field.value).toBe('ein altes neues Wort')
  })

  it('tells the form and is marked as dictated, without taking the focus', () => {
    const field = textarea('|')
    const other = add('<input>')
    other.focus()
    const seen = vi.fn(() => isDictatedInput())
    field.addEventListener('input', seen)
    insertDictated(field, 'Hallo', true)
    expect(seen).toHaveReturnedWith(true)
    expect(isDictatedInput()).toBe(false)
    expect(other).toHaveFocus()
  })

  it('uses the command of the browser in the focused field, so that undo works', () => {
    const field = textarea('von |nach')
    field.focus()
    const execCommand = vi.fn((_command: string, _ui: boolean, text: string) => {
      field.setRangeText(text, field.selectionStart, field.selectionEnd, 'end')
      return true
    })
    Object.assign(document, { execCommand })
    insertDictated(field, 'Nord', true)
    expect(execCommand).toHaveBeenCalledExactlyOnceWith('insertText', false, 'Nord ')
    expect(field.value).toBe('von Nord nach')
  })

  it('still inserts when the browser ignores the command', () => {
    const field = textarea('|')
    field.focus()
    Object.assign(document, { execCommand: () => false })
    insertDictated(field, 'Hallo', true)
    expect(field.value).toBe('Hallo')
  })
})

it('does not insert twice into a field that changes what is typed', () => {
  const field = textarea('|')
  field.focus()
  Object.assign(document, {
    execCommand: (_command: string, _ui: boolean, text: string) => (field.value = text.toUpperCase()),
  })
  insertDictated(field, 'Hallo', true)
  expect(field.value).toBe('HALLO')
})

describe('pressing the microphone of a field', () => {
  it('puts the caret behind the text when nobody was in the field yet', () => {
    const field = textarea('|Alter Text')
    focusForDictation(field)
    insertDictated(field, 'neu', true)
    expect(field.value).toBe('Alter Text neu')
  })

  it('leaves the caret where the user put it', () => {
    const field = textarea('|Alter Text')
    field.focus()
    focusForDictation(field)
    expect(field.selectionEnd).toBe(0)

    const other = textarea('Alter| Text')
    focusForDictation(other)
    expect(other.selectionEnd).toBe(5)
  })
})

describe('text without room', () => {
  it.each([
    ['ab|', 9, 'eins zwei drei', 'ab eins', 'zwei drei'],
    ['ab|', 11, 'eins zwei drei', 'ab eins zwei'.slice(0, 7), 'zwei drei'],
    ['ab|', 12, 'eins zwei drei', 'ab eins zwei', 'drei'],
    ['ab|', 5, 'eins', 'ab', 'eins'],
    ['ab|', 2, 'eins', 'ab', 'eins'],
  ])('%j with at most %i characters', (content, limit, text, value, rest) => {
    const field = textarea(content, limit)
    expect(insertDictated(field, text, true)).toBe(rest)
    expect(field.value).toBe(value)
  })

  it.each([
    ['removed', (field: HTMLTextAreaElement) => field.remove()],
    ['disabled', (field: HTMLTextAreaElement) => (field.disabled = true)],
    ['read-only', (field: HTMLTextAreaElement) => (field.readOnly = true)],
  ])('comes back whole from a field that is %s', (_name, change) => {
    const field = textarea('ab|')
    change(field)
    expect(insertDictated(field, 'eins', true)).toBe('eins')
    expect(field.value).toBe('ab')
  })
})

it('writes into an editable area', () => {
  const area = add('<div contenteditable="true">Abend</div>')
  insertDictated(area, 'Runde', true)
  insertDictated(area, 'heute', false)
  expect(area).toHaveTextContent('Abend Runde heute')
})
