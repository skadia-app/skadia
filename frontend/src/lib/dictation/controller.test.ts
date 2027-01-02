import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { DictationController, Meter, type Notice } from './controller'
import { MicrophoneError, type MicrophoneHandlers } from './microphone'
import { RecognitionError, type Recognized } from './transcriber'

interface Microphone extends MicrophoneHandlers {
  close: ReturnType<typeof vi.fn<() => void>>
}

let microphones: Microphone[]
const recognize = vi.fn<(pcm: Int16Array, final: boolean) => Promise<Recognized>>()
const openMicrophone = vi.fn<(handlers: MicrophoneHandlers) => Promise<() => void>>()
const notify = vi.fn<(notice: Notice) => void>()
let controller: DictationController
let field: HTMLTextAreaElement

beforeEach(() => {
  vi.useFakeTimers()
  vi.resetAllMocks()
  microphones = []
  openMicrophone.mockImplementation(async handlers => {
    const close = vi.fn()
    microphones.push({ ...handlers, close })
    return close
  })
  hears('Hallo.')
  controller = new DictationController({ openMicrophone, recognize, notify })
  document.body.innerHTML = '<textarea></textarea><textarea></textarea>'
  field = document.querySelector('textarea') as HTMLTextAreaElement
})
afterEach(() => void vi.useRealTimers())

const later = (ms = 0) => vi.advanceTimersByTimeAsync(ms)
const phases = () => controller.getSnapshot().map(dictation => dictation.phase)
const speak = (microphone = microphones.at(-1)) => microphone?.onAudio(new Int16Array(8_000), 0.2)

/** The server understands these, one per request with audio. */
function hears(...texts: string[]) {
  recognize.mockImplementation(async pcm =>
    pcm.length === 0
      ? { text: '', samples: 0, speech: false }
      : { text: texts.shift() ?? '', samples: pcm.length, speech: true },
  )
}

async function start(target = field) {
  void controller.start(target)
  await later()
}

it('goes from the microphone to the text, and closes the microphone after the last syllable', async () => {
  void controller.start(field)
  expect(phases()).toEqual(['starting'])
  await later()
  expect(phases()).toEqual(['recording'])
  controller.stop()
  expect(phases()).toEqual(['recognizing'])
  expect(microphones[0].close).not.toHaveBeenCalled()
  speak()
  await later(200)
  expect(microphones[0].close).toHaveBeenCalledOnce()
  expect(field.value).toBe('Hallo.')
  expect(phases()).toEqual([])
  expect(notify).not.toHaveBeenCalled()
})

it('starts nothing when it was stopped before the browser gave the microphone', async () => {
  let give: (close: () => void) => void = () => {}
  openMicrophone.mockReturnValue(new Promise(resolve => (give = resolve)))
  await start()
  controller.stop()
  const close = vi.fn()
  give(close)
  await later()
  expect(close).toHaveBeenCalledOnce()
  expect(phases()).toEqual([])
  expect(recognize).not.toHaveBeenCalled()
})

it.each([
  [new MicrophoneError('denied'), 'denied'],
  [new Error('?'), 'broken'],
])('says why there is no microphone: %s', async (error, problem) => {
  openMicrophone.mockRejectedValue(error)
  await start()
  expect(notify).toHaveBeenCalledExactlyOnceWith({ kind: 'microphone', problem })
  expect(phases()).toEqual([])
})

it('recognizes what it has when the microphone is unplugged', async () => {
  await start()
  speak()
  microphones[0].onLost()
  await later(200)
  expect(field.value).toBe('Hallo.')
})

it('ends the first recording when another field starts, and keeps the order of the words', async () => {
  const second = document.querySelectorAll('textarea')[1]
  hears('eins', 'zwei')
  await start()
  speak()
  await start(second)
  speak()
  expect(phases()).toEqual(['recognizing', 'recording'])
  await later(200)
  controller.stop()
  await later(200)
  expect([field.value, second.value]).toEqual(['eins', 'zwei'])
})

it('replaces the selection with the first words only', async () => {
  hears('eins', 'zwei')
  field.value = 'alt'
  field.select()
  await start()
  for (let i = 0; i < 20; i++) speak()
  await later()
  expect(field.value).toBe('eins')
  field.select()
  speak()
  controller.stop()
  await later(200)
  expect(field.value).toBe('eins zwei')
})

it('offers the text that has no place any more, in one piece', async () => {
  hears('eins', 'zwei')
  await start()
  for (let i = 0; i < 20; i++) speak()
  field.remove()
  await later()
  expect(phases()).toEqual(['recognizing'])
  speak()
  await later(200)
  expect(notify).toHaveBeenCalledExactlyOnceWith({ kind: 'leftover', text: 'eins zwei' })
})

it('tells whether all words arrived', async () => {
  await start()
  speak()
  const complete = controller.complete(field)
  await later(200)
  await expect(complete).resolves.toBe(true)
  await expect(controller.complete(field)).resolves.toBe(true)

  field.maxLength = field.value.length
  await start()
  speak()
  hears('mehr')
  const cut = controller.complete(field)
  await later(200)
  await expect(cut).resolves.toBe(false)
})

it('throws away what is open on discard, and keeps what stands in the field', async () => {
  await start()
  for (let i = 0; i < 20; i++) speak()
  await later()
  speak()
  const complete = controller.complete(field)
  controller.discard()
  await expect(complete).resolves.toBe(false)
  await later(1_000)
  expect(field.value).toBe('Hallo.')
  expect(microphones[0].close).toHaveBeenCalledOnce()
  expect(phases()).toEqual([])
})

it('keeps the audio after a failure for another attempt', async () => {
  recognize.mockRejectedValue(new RecognitionError('refused'))
  await start()
  speak()
  controller.stop()
  await later(200)
  const notice = notify.mock.calls[0][0]
  expect(notice).toMatchObject({ kind: 'unfinished', failure: 'failed' })
  expect(phases()).toEqual([])

  hears('Doch.')
  if (notice.kind === 'unfinished') notice.retry()
  expect(phases()).toEqual(['recognizing'])
  await later()
  expect(field.value).toBe('Doch.')
  expect(phases()).toEqual([])
})

it.each(['refused', 'off', 'signedOut'] as const)(
  'does not call the text complete when the rest is %s',
  async problem => {
    field.value = 'Erster Teil'
    await start()
    speak()
    recognize.mockRejectedValue(new RecognitionError(problem))
    const complete = controller.complete(field)
    await later(200)
    await expect(complete).resolves.toBe(false)
  },
)

it('misses nothing when it is completed before the microphone was open', async () => {
  openMicrophone.mockReturnValue(new Promise(() => {}))
  await start()
  await expect(controller.complete(field)).resolves.toBe(true)
  expect(phases()).toEqual([])
})

it('tries again only after the recordings that are still open', async () => {
  recognize.mockRejectedValue(new RecognitionError('refused'))
  await start()
  speak()
  controller.stop()
  await later(200)
  hears('zwei', 'eins')
  await start()
  speak()
  const notice = notify.mock.calls[0][0]
  if (notice.kind === 'unfinished') notice.retry()
  await later(1_000)
  expect(field.value).toBe('')
  // The one that listens stays the last, as that is the one on display.
  expect(phases()).toEqual(['recognizing', 'recording'])
  controller.stop()
  await later(200)
  expect(field.value).toBe('zwei eins')
  expect(phases()).toEqual([])
})

it.each([
  ['off', [[{ kind: 'off' }]]],
  // The page shows the login on its own.
  ['signedOut', []],
] as const)('ends the recording when the answer is %s', async (problem, notices) => {
  recognize.mockRejectedValue(new RecognitionError(problem))
  await start()
  expect(notify.mock.calls).toEqual(notices)
  expect(phases()).toEqual([])
  expect(microphones[0].close).toHaveBeenCalledOnce()
})

it('measures loudness on a scale that fits voices, and notices a dead microphone', () => {
  const meter = new Meter()
  const signal = meter.lastSignal
  vi.advanceTimersByTime(5_000)
  meter.push(1_200, 0)
  expect(meter.lastSignal).toBe(signal)
  for (const loudness of [0.003, 0.02, 0.2, 1]) meter.push(1_200, loudness)
  expect(meter.lastSignal).toBe(Date.now())
  expect(meter.levels[0]).toBe(0)
  expect(meter.levels).toEqual([...meter.levels].sort((a, b) => a - b))
  expect(meter.levels[2]).toBeGreaterThan(0.3)
  expect(meter.levels[4]).toBe(1)
})

it('counts the text as complete when the user went on after the notice about missing words', async () => {
  const missing = [true, false]
  recognize.mockImplementation(async pcm => {
    const speech = pcm.length > 0
    return { text: speech ? 'Teil' : '', samples: pcm.length, speech, incomplete: speech && missing.shift() }
  })
  await start()
  for (let i = 0; i < 20; i++) speak()
  await later()
  expect(notify).toHaveBeenCalledExactlyOnceWith({ kind: 'incomplete' })
  expect(field.value).toBe('Teil')
  speak()
  const complete = controller.complete(field)
  await later(200)
  expect(await complete).toBe(true)
  expect(field.value).toBe('Teil Teil')
  expect(notify).toHaveBeenCalledOnce()
})
