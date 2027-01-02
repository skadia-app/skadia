import { act, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useState } from 'react'
import { MemoryRouter, useNavigate } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { SpeechStatus } from '@/api/speech'
import ChatInput from '@/components/chat/ChatInput'
import { ModalShell } from '@/components/ui/ModalShell'
import type { MicrophoneHandlers } from '@/lib/dictation/microphone'
import { RecognitionError, type Recognized } from '@/lib/dictation/transcriber'
import { DictationProvider } from './DictationProvider'
import { DictationTextarea } from './DictationTextarea'

const mocks = vi.hoisted(() => ({
  getSpeech: vi.fn(),
  prepareSpeech: vi.fn(),
  recognizeSpeech: vi.fn(),
  openMicrophone: vi.fn(),
  allowed: vi.fn(),
  addToast: vi.fn(),
  clearGroup: vi.fn(),
  choice: 'interface',
}))

vi.mock('@/api/speech', async original => ({
  ...(await original<typeof import('@/api/speech')>()),
  getSpeech: mocks.getSpeech,
  prepareSpeech: mocks.prepareSpeech,
  recognizeSpeech: mocks.recognizeSpeech,
}))
vi.mock('@/lib/dictation/microphone', async original => ({
  ...(await original<typeof import('@/lib/dictation/microphone')>()),
  openMicrophone: mocks.openMicrophone,
  microphoneAllowedHere: mocks.allowed,
}))
vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: { features: { ml_service: { configured: true } } } }),
}))
vi.mock('@/hooks/useSpeechLanguage', () => ({ useSpeechLanguage: () => ({ choice: mocks.choice }) }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: mocks.addToast, clearGroup: mocks.clearGroup }) }))
vi.mock('@/providers/UserProvider', () => ({
  ANONYMOUS_USER_ID: 'anon',
  useCurrentUserId: () => 'anna',
  useUser: () => ({ locale: 'fr' }),
}))

const KEYS = { key: 'D', code: 'KeyD', ctrlKey: true, shiftKey: true }
const onSend = vi.fn<(message: string, conversation?: string) => Promise<boolean>>()
const closeMicrophone = vi.fn()
let microphone: MicrophoneHandlers
let texts: string[]
let client: QueryClient

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: false })
  vi.clearAllMocks()
  onSend.mockResolvedValue(true)
  localStorage.clear()
  HTMLCanvasElement.prototype.getContext = (() => null) as typeof HTMLCanvasElement.prototype.getContext
  mocks.choice = 'interface'
  mocks.allowed.mockReturnValue(true)
  mocks.openMicrophone.mockImplementation(async (handlers: MicrophoneHandlers) => {
    microphone = handlers
    return closeMicrophone
  })
  texts = ['Hallo.']
  mocks.recognizeSpeech.mockImplementation(async (pcm: Int16Array): Promise<Recognized> => {
    if (pcm.length === 0) return { text: '', samples: 0, speech: false }
    await new Promise(resolve => setTimeout(resolve, 500))
    return { text: texts.shift() ?? '', samples: pcm.length, speech: true }
  })
})
afterEach(() => void vi.useRealTimers())

function Page({ conversation }: { conversation?: string }) {
  const [dialog, setDialog] = useState(false)
  const navigate = useNavigate()
  return (
    <>
      <input aria-label="Name" />
      <DictationTextarea aria-label="Notiz" />
      <button onClick={() => setDialog(true)}>Dialog</button>
      <button onClick={() => void navigate('/anders')}>Weiter</button>
      {dialog && (
        <ModalShell onClose={() => setDialog(false)}>
          <input aria-label="Im Dialog" />
        </ModalShell>
      )}
      <ChatInput onSend={message => onSend(message, conversation)} conversation={conversation} />
    </>
  )
}

const app = (conversation?: string) => (
  <QueryClientProvider client={client}>
    <MemoryRouter>
      <DictationProvider>
        <Page conversation={conversation} />
      </DictationProvider>
    </MemoryRouter>
  </QueryClientProvider>
)

async function show(state: SpeechStatus['state'] = 'ready') {
  client = new QueryClient()
  mocks.getSpeech.mockResolvedValue({ state, present: 0, size: 0 })
  const view = render(app('one'))
  await wait()
  return view
}

const wait = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms))
const keyDown = (init: KeyboardEventInit = KEYS) => fireEvent.keyDown(document.activeElement ?? document.body, init)
const keyUp = () => fireEvent.keyUp(document.activeElement ?? document.body, KEYS)
const speak = () => act(async () => microphone.onAudio(new Int16Array(8_000), 0.2))
const stopButtons = () => screen.queryAllByRole('button', { name: 'Aufnahme beenden' })

async function press(heldFor = 50) {
  keyDown()
  await wait(heldFor)
  keyUp()
  await wait()
}

function focus(name: string): HTMLInputElement {
  const field = screen.getByLabelText<HTMLInputElement>(name)
  field.focus()
  return field
}

describe('the shortcut', () => {
  it('starts with a short press and stops with the next', async () => {
    await show()
    const field = focus('Name')
    await press()
    expect(stopButtons()).toHaveLength(1)
    expect(screen.getByRole('status')).toHaveTextContent('Aufnahme läuft')
    await speak()
    await press()
    expect(screen.getByRole('status')).toHaveTextContent('wird erkannt')
    await wait(1_000)
    expect(field).toHaveValue('Hallo.')
    expect(stopButtons()).toHaveLength(0)
    expect(mocks.recognizeSpeech).toHaveBeenLastCalledWith(expect.anything(), 'fr', true, expect.anything())
  })

  it('records only while it is held, without minding repeated presses', async () => {
    await show()
    const field = focus('Name')
    keyDown()
    await wait(200)
    keyDown({ ...KEYS, repeat: true })
    await wait(200)
    expect(stopButtons()).toHaveLength(1)
    await speak()
    keyUp()
    await wait(1_000)
    expect(field).toHaveValue('Hallo.')
    expect(mocks.openMicrophone).toHaveBeenCalledOnce()
  })

  it('starts nothing when a held press is over before the browser gives the microphone', async () => {
    await show()
    focus('Name')
    let give: (close: () => void) => void = () => {}
    mocks.openMicrophone.mockReturnValue(new Promise(resolve => (give = resolve)))
    await press(2_000)
    give(closeMicrophone)
    await wait()
    expect(closeMicrophone).toHaveBeenCalledOnce()
    expect(stopButtons()).toHaveLength(0)
  })

  it('ends a held recording when the window loses the keyboard, and lets a switched one run', async () => {
    await show()
    focus('Name')
    await press()
    fireEvent.blur(window)
    await wait()
    expect(stopButtons()).toHaveLength(1)
    await press()
    await wait(1_000)

    keyDown()
    await wait(400)
    fireEvent.blur(window)
    await wait()
    expect(stopButtons()).toHaveLength(0)
  })

  it('moves to another field', async () => {
    texts = ['eins', 'zwei']
    await show()
    const name = focus('Name')
    await press()
    await speak()
    const note = focus('Notiz')
    await press()
    await speak()
    await press()
    await wait(2_000)
    expect([name.value, note.value]).toEqual(['eins', 'zwei'])
  })

  it('asks for a field when there is none', async () => {
    await show()
    await press()
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({ title: 'Setze den Cursor zuerst in ein Textfeld.' }),
    )
    expect(mocks.openMicrophone).not.toHaveBeenCalled()
  })

  it('belongs to the browser while dictation is off', async () => {
    await show('off')
    focus('Name')
    expect(keyDown()).toBe(true)
    expect(screen.queryByRole('button', { name: 'Diktieren' })).toBeNull()
  })
})

describe('availability', () => {
  it('has a missing model loaded, and notices when it is ready', async () => {
    mocks.prepareSpeech.mockResolvedValue({ state: 'loading', present: 0, size: 1 })
    await show('missing')
    expect(mocks.prepareSpeech).toHaveBeenCalledOnce()
    const reason = 'Das Modell für die Spracheingabe lädt noch.'
    const [button] = screen.getAllByRole('button', { name: reason })
    expect(button).toHaveAttribute('aria-disabled', 'true')
    fireEvent.click(button)
    expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ title: reason }))
    expect(mocks.openMicrophone).not.toHaveBeenCalled()

    mocks.getSpeech.mockResolvedValue({ state: 'ready', present: 1, size: 1 })
    await wait(61_000)
    expect(screen.getAllByRole('button', { name: 'Diktieren' })).toHaveLength(2)
  })

  it.each(['ready', 'missing'] as const)('says that the microphone needs HTTPS when the model is %s', async state => {
    mocks.allowed.mockReturnValue(false)
    await show(state)
    expect(mocks.prepareSpeech).not.toHaveBeenCalled()
    expect(
      screen.getAllByRole('button', { name: 'Der Browser gibt das Mikrofon nur über HTTPS oder auf localhost frei.' }),
    ).toHaveLength(2)
  })
})

describe('Esc', () => {
  it('belongs to the recording first, also while it is recognized, and then to the dialog', async () => {
    await show()
    fireEvent.click(screen.getByText('Dialog'))
    const field = focus('Im Dialog')
    await press()
    await speak()
    await press()
    await wait(200)
    keyDown({ key: 'Escape' })
    await wait(2_000)
    expect(field).toBeInTheDocument()
    expect(field).toHaveValue('')
    keyDown({ key: 'Escape' })
    await wait()
    expect(field).not.toBeInTheDocument()
  })
})

it('offers the text to copy when the dialog with the field closes', async () => {
  await show()
  fireEvent.click(screen.getByText('Dialog'))
  focus('Im Dialog')
  await press()
  await speak()
  // The backdrop, as Esc belongs to the recording.
  fireEvent.click(screen.getByRole('dialog').firstElementChild as Element)
  await speak()
  await wait(2_000)
  expect(mocks.addToast).toHaveBeenCalledWith(
    expect.objectContaining({ message: 'Hallo.', action: expect.objectContaining({ label: 'Kopieren' }) }),
  )
})

it('shows the text again when it cannot be copied', async () => {
  vi.stubGlobal('navigator', { ...navigator, clipboard: { writeText: () => Promise.reject(new Error('denied')) } })
  await show()
  fireEvent.click(screen.getByText('Dialog'))
  focus('Im Dialog')
  await press()
  await speak()
  fireEvent.click(screen.getByRole('dialog').firstElementChild as Element)
  await speak()
  await wait(2_000)
  const [notice] = mocks.addToast.mock.calls.map(([toast]) => toast).filter(toast => toast.message === 'Hallo.')
  mocks.addToast.mockClear()
  notice.action.onClick()
  await wait()
  expect(mocks.addToast.mock.calls.map(([toast]) => [toast.type, toast.message])).toEqual([
    ['warning', 'Hallo.'],
    ['error', undefined],
  ])
  vi.unstubAllGlobals()
})

it('ends the recording on another page and still recognizes the rest', async () => {
  await show()
  const field = focus('Name')
  await press()
  await speak()
  fireEvent.click(screen.getByText('Weiter'))
  await wait(1_000)
  expect(stopButtons()).toHaveLength(0)
  expect(field).toHaveValue('Hallo.')
})

it('throws the audio away when the account leaves', async () => {
  const view = await show()
  focus('Name')
  await press()
  await speak()
  view.unmount()
  await wait(5_000)
  expect(closeMicrophone).toHaveBeenCalledOnce()
  expect(mocks.clearGroup).toHaveBeenCalledWith('dictation-unfinished')
  expect(mocks.recognizeSpeech.mock.calls.every(([pcm]) => pcm.length === 0)).toBe(true)
})

it('asks the server again when dictation was switched off during a recording', async () => {
  await show()
  focus('Name')
  mocks.recognizeSpeech.mockRejectedValue(new RecognitionError('off'))
  mocks.getSpeech.mockResolvedValue({ state: 'off', present: 0, size: 0 })
  await press()
  await wait()
  expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'warning' }))
  expect(screen.queryByRole('button', { name: 'Diktieren' })).toBeNull()
})

it('uses the language of the account', async () => {
  mocks.choice = 'auto'
  await show()
  focus('Name')
  await press()
  expect(mocks.recognizeSpeech).toHaveBeenCalledWith(expect.anything(), 'auto', false, expect.anything())
})

describe('a field with its own microphone', () => {
  it('shows the recording in place of the button and keeps the focus in the text', async () => {
    await show()
    const field = screen.getByLabelText('Notiz')
    const [button] = screen.getAllByRole('button', { name: 'Diktieren' })
    expect(button).toHaveAttribute('title', 'Diktieren (Strg+Umschalt+D)')
    fireEvent.click(button)
    await wait()
    expect(field).toHaveFocus()
    expect(stopButtons()).toHaveLength(1)
    expect(field.parentElement).toContainElement(stopButtons()[0])
    fireEvent.click(stopButtons()[0])
    await wait(1_000)
    expect(screen.getAllByRole('button', { name: 'Diktieren' })).toHaveLength(2)
  })

  it('says so when the microphone sends nothing', async () => {
    await show()
    fireEvent.click(screen.getAllByRole('button', { name: 'Diktieren' })[0])
    await wait(4_000)
    expect(screen.getByText('Kein Ton vom Mikrofon')).toBeInTheDocument()
  })
})

describe('sending to the assistant while dictation runs', () => {
  const chat = () => screen.getByPlaceholderText<HTMLTextAreaElement>('Frag mich etwas…')
  const enter = () => fireEvent.keyDown(chat(), { key: 'Enter' })

  async function dictate() {
    const view = await show()
    chat().focus()
    fireEvent.change(chat(), { target: { value: 'Erster Teil' } })
    await press()
    await speak()
    return view
  }

  it('waits for the last words and sends once', async () => {
    await dictate()
    expect(screen.getByRole('button', { name: 'Senden' })).toBeEnabled()
    enter()
    enter()
    await wait(300)
    enter()
    expect(onSend).not.toHaveBeenCalled()
    await wait(1_000)
    expect(onSend).toHaveBeenCalledExactlyOnceWith('Erster Teil Hallo.', 'one')
    expect(chat()).toHaveValue('')
  })

  it('keeps the message for another look when words are missing', async () => {
    mocks.recognizeSpeech.mockImplementation(async (pcm: Int16Array): Promise<Recognized> => {
      const speech = pcm.length > 0
      return { text: speech ? 'Hal' : '', samples: pcm.length, speech, incomplete: speech }
    })
    await dictate()
    enter()
    await wait(1_000)
    expect(onSend).not.toHaveBeenCalled()
    expect(chat()).toHaveValue('Erster Teil Hal')
    const title = 'Ein Teil der Aufnahme wurde nicht erkannt. Prüfe den Text.'
    // Later hints must not replace it.
    expect(mocks.addToast).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({ title, duration: 0, group: 'dictation-incomplete' }),
    )
    enter()
    await wait()
    expect(onSend).toHaveBeenCalledExactlyOnceWith('Erster Teil Hal', 'one')
  })

  it('gives the message back with the last words when it could not be sent', async () => {
    onSend.mockResolvedValue(false)
    await dictate()
    enter()
    await wait(1_500)
    expect(onSend).toHaveBeenCalledOnce()
    expect(chat()).toHaveValue('Erster Teil Hallo.')
  })

  it('does not send when the user goes on typing, but inserts the rest', async () => {
    await dictate()
    enter()
    await wait()
    fireEvent.change(chat(), { target: { value: 'Ach' } })
    await wait(1_000)
    expect(onSend).not.toHaveBeenCalled()
    expect(chat()).toHaveValue('Ach Hallo.')
  })

  it.each([
    ['Esc', () => keyDown({ key: 'Escape' })],
    ['a failure', () => mocks.recognizeSpeech.mockRejectedValue(new RecognitionError('refused'))],
    ['too little room', () => chat().setAttribute('maxlength', '13')],
  ])('does not send after %s', async (_name, interrupt) => {
    await dictate()
    interrupt()
    if (_name !== 'Esc') enter()
    await wait(2_000)
    expect(onSend).not.toHaveBeenCalled()
    expect(chat()).toHaveValue('Erster Teil')
  })

  it('keeps the message when the user opens another conversation meanwhile', async () => {
    const view = await dictate()
    enter()
    await wait()
    view.rerender(app('two'))
    await wait(1_000)
    expect(onSend).not.toHaveBeenCalled()
    expect(chat()).toHaveValue('Erster Teil Hallo.')
    enter()
    await wait()
    expect(onSend).toHaveBeenCalledExactlyOnceWith('Erster Teil Hallo.', 'two')
  })

  it('sends a typed message at once while the microphone is still opening', async () => {
    await show()
    chat().focus()
    fireEvent.change(chat(), { target: { value: 'Fertig' } })
    mocks.openMicrophone.mockReturnValue(new Promise(() => {}))
    await press()
    enter()
    await wait()
    expect(onSend).toHaveBeenCalledExactlyOnceWith('Fertig', 'one')
  })
})
