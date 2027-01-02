/** Writes dictated text into fields that belong to other parts of the page. */

const TEXT_INPUTS = new Set(['text', 'search'])
/** Keyboards for numbers and addresses mark text fields that take no prose. */
const TECHNICAL_KEYBOARDS = new Set(['numeric', 'decimal', 'tel', 'email', 'url', 'none'])

/** Set on text fields that hold secrets, addresses or other technical values. */
export const NO_DICTATION = { 'data-dictation': 'off' } as const

/** The field for free text that has the focus, if there is one that can be written to. */
export function focusedTextField(): HTMLElement | null {
  const focused = document.activeElement
  if (!(focused instanceof HTMLElement) || focused.closest('[data-dictation="off"]')) return null
  const field = isTextControl(focused) ? focused : editableRoot(focused)
  if (!field || !isWritable(field)) return null
  if (TECHNICAL_KEYBOARDS.has(field.inputMode)) return null
  return field instanceof HTMLInputElement && !TEXT_INPUTS.has(field.type) ? null : field
}

function isTextControl(field: Element): field is HTMLInputElement | HTMLTextAreaElement {
  return field instanceof HTMLInputElement || field instanceof HTMLTextAreaElement
}

function editableRoot(element: HTMLElement): HTMLElement | null {
  let root = element.closest<HTMLElement>('[contenteditable]:not([contenteditable="false"])')
  while (root?.parentElement?.isContentEditable) root = root.parentElement
  return root
}

/** Focuses a field whose microphone was pressed. */
export function focusForDictation(field: HTMLElement): void {
  if (field === document.activeElement) return
  field.focus()
  // The caret of a field that nobody has been in yet stands before the text.
  if (isTextControl(field) && field.selectionEnd === 0) field.setSelectionRange(field.value.length, field.value.length)
}

/** False once the field is gone, locked or disabled. */
export function isWritable(field: HTMLElement): boolean {
  if (!field.isConnected || field.matches(':disabled')) return false
  return !(isTextControl(field) && field.readOnly)
}

let inserting = false

/** Whether the input event at hand comes from dictation and not from typing. */
export function isDictatedInput(): boolean {
  return inserting
}

/**
 * Puts the text at the caret and returns what did not fit. A selection is only
 * replaced on request, otherwise the text goes behind it. The form notices the
 * input as if it was typed.
 */
export function insertDictated(field: HTMLElement, text: string, replaceSelection: boolean): string {
  if (!isWritable(field)) return text
  inserting = true
  try {
    return isTextControl(field)
      ? insertIntoControl(field, text, replaceSelection)
      : insertIntoEditable(field, text, replaceSelection)
  } finally {
    inserting = false
  }
}

function insertIntoControl(
  field: HTMLInputElement | HTMLTextAreaElement,
  text: string,
  replaceSelection: boolean,
): string {
  const end = field.selectionEnd ?? field.value.length
  const start = replaceSelection ? (field.selectionStart ?? end) : end
  const before = field.value.slice(0, start)
  const after = field.value.slice(end)
  // A limit of -1 means none.
  const room = field.maxLength < 0 ? Infinity : field.maxLength - before.length - after.length
  const [piece, rest] = spaced(text, before, after, room)
  if (!piece) return rest

  const followsCaret = end === field.value.length
  if (field.selectionStart !== start) field.setSelectionRange(start, end)
  const { value } = field
  // Some forms change what is typed, so any change counts.
  if (!typeInto(field, piece, () => field.value !== value)) {
    field.setRangeText(piece, start, end, 'end')
    field.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertText', data: piece }))
  }
  if (followsCaret) field.scrollTop = field.scrollHeight
  return rest
}

function insertIntoEditable(field: HTMLElement, text: string, replaceSelection: boolean): string {
  const selection = window.getSelection()
  const range = selection?.rangeCount ? selection.getRangeAt(0).cloneRange() : document.createRange()
  if (!field.contains(range.commonAncestorContainer)) {
    range.selectNodeContents(field)
    range.collapse(false)
  }
  if (!replaceSelection) range.collapse(false)
  const before = document.createRange()
  before.selectNodeContents(field)
  before.setEnd(range.startContainer, range.startOffset)
  const after = document.createRange()
  after.selectNodeContents(field)
  after.setStart(range.endContainer, range.endOffset)
  const [piece] = spaced(text, before.toString(), after.toString(), Infinity)

  const ownsFocus = field.contains(document.activeElement)
  if (ownsFocus) {
    selection?.removeAllRanges()
    selection?.addRange(range)
  }
  const content = field.textContent
  if (ownsFocus && typeInto(field, piece, () => field.textContent !== content)) return ''
  range.deleteContents()
  range.insertNode(document.createTextNode(piece))
  field.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertText', data: piece }))
  return ''
}

/**
 * The command of the browser is the only way that keeps Ctrl+Z working for the
 * user. It is deprecated without a replacement and needs the focus.
 */
function typeInto(field: HTMLElement, piece: string, arrived: () => boolean): boolean {
  if (!field.contains(document.activeElement) || typeof document.execCommand !== 'function') return false
  document.execCommand('insertText', false, piece)
  return arrived()
}

/**
 * Whether the text ends with a quote that is still to be filled. Languages
 * disagree on which quotes open, but before those stands a space or nothing.
 * French also puts one before the closing quote, so there the number decides.
 */
function endsWithOpeningQuote(text: string): boolean {
  if (!/(^|\s)["'“”‘«»]$/.test(text)) return false
  return !/[«»]$/.test(text) || (text.match(/[«»]/g)?.length ?? 0) % 2 === 1
}

/** Adds the spaces that are missing around the text and cuts it at a word if there is no room for all of it. */
function spaced(text: string, before: string, after: string, room: number): [piece: string, rest: string] {
  const words = text.trim()
  const lead = /[^\s([{„‚¿¡]$/.test(before) && !endsWithOpeningQuote(before) && !/^[.,;:!?)\]}…]/.test(words) ? ' ' : ''
  const trail = /^[^\s.,;:!?)\]}…“”»]/.test(after) ? ' ' : ''
  if (lead.length + words.length + trail.length <= room) return [lead + words + trail, '']

  const fitting = words.slice(0, Math.max(0, room - lead.length - trail.length) + 1)
  const cut = Math.max(0, fitting.search(/\s\S*$/))
  if (cut === 0) return ['', words]
  return [lead + words.slice(0, cut) + trail, words.slice(cut).trim()]
}
