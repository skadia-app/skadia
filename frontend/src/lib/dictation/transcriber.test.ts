import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { SAMPLE_RATE } from './resampler'
import { RecognitionError, type Recognized, type RequestProblem, TIMING, Transcriber } from './transcriber'

const BLOCK = 800
const seconds = (count: number) => count * SAMPLE_RATE

interface Request {
  pcm: Int16Array
  final: boolean
  signal: AbortSignal
  answer: (answer: Partial<Recognized>) => Promise<void>
  fail: (problem: RequestProblem, wait?: number) => Promise<void>
}

let requests: Request[]
const ports = { onText: vi.fn(), onIncomplete: vi.fn(), onSilence: vi.fn(), onDone: vi.fn(), onFailure: vi.fn() }

beforeEach(() => {
  vi.useFakeTimers()
  vi.clearAllMocks()
  requests = []
})
afterEach(() => void vi.useRealTimers())

const settled = () => vi.advanceTimersByTimeAsync(0)

/** A transcriber whose requests the test answers by hand. */
function manual() {
  const transcriber = new Transcriber({
    ...ports,
    recognize: (pcm, final, signal) =>
      new Promise((resolve, reject) => {
        signal.addEventListener('abort', () => reject(new DOMException('', 'AbortError')))
        requests.push({
          pcm,
          final,
          signal,
          answer: async answer => {
            resolve({ text: '', samples: pcm.length, speech: true, ...answer })
            await settled()
          },
          fail: async (problem, wait) => {
            reject(new RecognitionError(problem, wait))
            await settled()
          },
        })
      }),
  })
  return transcriber
}

/** Every block holds its own number, so that lost and repeated audio shows. */
let block = 0
beforeEach(() => {
  block = 0
})
function record(transcriber: Transcriber, duration: number, loudness: number) {
  for (let i = 0; i < Math.round(seconds(duration) / BLOCK); i++) {
    transcriber.push(new Int16Array(BLOCK).fill(block++ % 30_000), loudness)
  }
}
const speak = (transcriber: Transcriber, duration: number) => record(transcriber, duration, 0.2)
const rest = (transcriber: Transcriber, duration: number) => record(transcriber, duration, 0.001)

/** Started, with the request that loads the model answered. */
async function warm() {
  requests = []
  const transcriber = manual()
  transcriber.start()
  await requests[0].answer({ samples: 0 })
  requests = []
  return transcriber
}

describe('when it asks', () => {
  it('loads the model first and holds the audio back until then', async () => {
    const transcriber = manual()
    speak(transcriber, 2)
    rest(transcriber, 1)
    expect(requests).toHaveLength(0)
    transcriber.start()
    expect(requests).toMatchObject([{ final: false, pcm: { length: 0 } }])
    await requests[0].answer({ samples: 0 })
    expect(requests[1].pcm).toHaveLength(seconds(3))
  })

  it('after a rest, and once more if part of it stayed open', async () => {
    const transcriber = await warm()
    speak(transcriber, 1)
    rest(transcriber, 0.7)
    expect(requests).toHaveLength(0)
    rest(transcriber, 0.1)
    expect(requests).toHaveLength(1)
    await requests[0].answer({ samples: 0 })
    rest(transcriber, 0.9)
    expect(requests).toHaveLength(1)
    rest(transcriber, 0.1)
    expect(requests).toHaveLength(2)
    await requests[1].answer({ text: 'Hallo.' })
    rest(transcriber, 5)
    expect(requests).toHaveLength(2)
  })

  it('at the latest every ten seconds, one request at a time', async () => {
    const transcriber = await warm()
    speak(transcriber, 9.9)
    expect(requests).toHaveLength(0)
    speak(transcriber, 15)
    expect(requests).toHaveLength(1)
    expect(requests[0].pcm).toHaveLength(seconds(10))
  })

  it('with the last request at the end, and at once without audio', async () => {
    const transcriber = await warm()
    speak(transcriber, 1)
    transcriber.finish()
    expect(requests).toMatchObject([{ final: true }])
    // The end is confirmed as a whole, whatever the answer says.
    await requests[0].answer({ text: 'Hallo.', samples: 10 })
    expect(ports.onText).toHaveBeenCalledExactlyOnceWith('Hallo.')
    expect(ports.onDone).toHaveBeenCalledOnce()

    const empty = await warm()
    empty.finish()
    expect(requests).toHaveLength(0)
    expect(ports.onDone).toHaveBeenCalledTimes(2)
  })
})

describe('long recordings against a server that confirms up to the last rest', () => {
  /** Answers with the numbers of the blocks it is done with, and loses some answers. */
  function numbering(loses: (request: number) => boolean) {
    const heard: number[] = []
    let count = 0
    let longest = 0
    const transcriber = new Transcriber({
      ...ports,
      onText: text => heard.push(...text.split(' ').map(Number)),
      recognize: async (pcm, final) => {
        longest = Math.max(longest, pcm.length)
        await new Promise(resolve => setTimeout(resolve, 1_500))
        if (pcm.length > 0 && loses(count++)) throw new TypeError('network')
        const samples = final ? pcm.length : Math.max(0, pcm.length - seconds(1))
        const blocks = Array.from({ length: samples / BLOCK }, (_, i) => pcm[i * BLOCK])
        return { text: blocks.join(' '), samples, speech: true }
      },
    })
    return { transcriber, heard, longest: () => longest }
  }

  it.each([
    ['ten minutes with rests', 600, (second: number) => second % 7 < 5, () => false],
    ['two minutes without a rest', 120, () => true, () => false],
    ['answers that get lost', 180, (second: number) => second % 9 < 7, (request: number) => request % 3 === 1],
  ])('%s: nothing is missing, double or out of order', async (_name, duration, speaks, loses) => {
    const { transcriber, heard, longest } = numbering(loses)
    transcriber.start()
    for (let second = 0; second < duration; second++) {
      if (speaks(second)) speak(transcriber, 1)
      else rest(transcriber, 1)
      await vi.advanceTimersByTimeAsync(1_000)
    }
    transcriber.finish()
    await vi.advanceTimersByTimeAsync(60_000)
    expect(heard).toEqual(Array.from({ length: block }, (_, i) => i))
    expect(longest()).toBeLessThanOrEqual(seconds(TIMING.request))
    expect(ports.onDone).toHaveBeenCalledOnce()
    expect(ports.onFailure).not.toHaveBeenCalled()
  })

  it('catches up in full requests after an outage', async () => {
    let down = true
    const { transcriber, heard, longest } = numbering(() => down)
    transcriber.start()
    for (let second = 0; second < 150; second++) {
      if (second === 120) down = false
      speak(transcriber, 1)
      await vi.advanceTimersByTimeAsync(1_000)
    }
    transcriber.finish()
    await vi.advanceTimersByTimeAsync(30_000)
    expect(heard).toEqual(Array.from({ length: block }, (_, i) => i))
    expect(longest()).toBe(seconds(TIMING.request))
  })
})

describe('silence', () => {
  it('ends after a minute that the server calls silent', async () => {
    const transcriber = await warm()
    for (let i = 0; i < 6; i++) {
      expect(ports.onSilence).not.toHaveBeenCalled()
      rest(transcriber, 10)
      await requests[i].answer({ speech: false })
    }
    expect(ports.onSilence).toHaveBeenCalledOnce()
  })

  it('starts again after speech', async () => {
    const transcriber = await warm()
    for (let i = 0; i < 10; i++) {
      rest(transcriber, 10)
      await requests[i].answer({ speech: i === 4 })
    }
    expect(ports.onSilence).not.toHaveBeenCalled()
  })
})

describe('problems', () => {
  async function ended(problem: RequestProblem) {
    const transcriber = await warm()
    speak(transcriber, 1)
    transcriber.finish()
    await requests[0].fail(problem)
    return transcriber
  }

  it('waits as long as the server asks, then longer each time', async () => {
    const transcriber = await warm()
    speak(transcriber, 10)
    await requests[0].fail('again', 5_000)
    await vi.advanceTimersByTimeAsync(4_999)
    expect(requests).toHaveLength(1)
    await vi.advanceTimersByTimeAsync(1)
    expect(requests).toHaveLength(2)
    expect(requests[1].pcm).toEqual(requests[0].pcm)
    await requests[1].fail('again')
    await vi.advanceTimersByTimeAsync(1_999)
    expect(requests).toHaveLength(2)
    await vi.advanceTimersByTimeAsync(1)
    expect(requests).toHaveLength(3)
  })

  it('goes on recording through an outage, and gives up when too much is open', async () => {
    const transcriber = await warm()
    for (let second = 0; second < 180; second++) {
      speak(transcriber, 1)
      await requests.at(-1)?.fail('again')
      await vi.advanceTimersByTimeAsync(1_000)
    }
    expect(ports.onFailure).not.toHaveBeenCalled()
    speak(transcriber, 1)
    expect(ports.onFailure).toHaveBeenCalledExactlyOnceWith('behind')
  })

  it('gives up half a minute after the end, and keeps the audio for another attempt', async () => {
    const transcriber = await ended('again')
    while (ports.onFailure.mock.calls.length === 0) {
      await vi.advanceTimersByTimeAsync(1_000)
      await requests.at(-1)?.fail('again')
      expect(requests.length).toBeLessThan(20)
    }
    expect(ports.onFailure).toHaveBeenCalledExactlyOnceWith('failed')

    transcriber.retry()
    expect(requests.at(-1)).toMatchObject({ final: true, pcm: requests[0].pcm })
    await requests.at(-1)?.answer({ text: 'Hallo.' })
    expect(ports.onText).toHaveBeenCalledExactlyOnceWith('Hallo.')
    expect(ports.onDone).toHaveBeenCalledOnce()
  })

  it('stops after the second request that took too long', async () => {
    await ended('tooSlow')
    expect(ports.onFailure).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1_000)
    // This one never answers.
    await vi.advanceTimersByTimeAsync(TIMING.answer)
    expect(requests[1].signal.aborted).toBe(true)
    expect(ports.onFailure).toHaveBeenCalledExactlyOnceWith('tooSlow')
  })

  it.each([
    ['off', 'off'],
    ['signedOut', 'signedOut'],
    ['refused', 'failed'],
  ] as const)('ends at once when the answer is %s', async (problem, failure) => {
    await ended(problem)
    expect(ports.onFailure).toHaveBeenCalledExactlyOnceWith(failure)
  })

  it('goes on after a failure before its turn came', async () => {
    const transcriber = manual()
    speak(transcriber, 181)
    expect(ports.onFailure).toHaveBeenCalledExactlyOnceWith('behind')
    transcriber.start()
    expect(requests).toHaveLength(0)
    transcriber.retry()
    expect(requests).toHaveLength(1)
  })

  it('has its full patience when it had to wait for its turn', async () => {
    const transcriber = manual()
    speak(transcriber, 1)
    transcriber.finish()
    await vi.advanceTimersByTimeAsync(60_000)
    transcriber.start()
    // The model loads slowly, too.
    await vi.advanceTimersByTimeAsync(40_000)
    await requests[0].answer({ samples: 0 })
    await requests[1].fail('again')
    expect(ports.onFailure).not.toHaveBeenCalled()
  })

  it('gives up on a server that confirms nothing after the end', async () => {
    const transcriber = await warm()
    speak(transcriber, 50)
    transcriber.finish()
    await requests[0].answer({ samples: 0 })
    while (ports.onFailure.mock.calls.length === 0) {
      await vi.advanceTimersByTimeAsync(1_000)
      await requests.at(-1)?.answer({ samples: 0 })
      expect(requests.length).toBeLessThan(20)
    }
    expect(ports.onFailure).toHaveBeenCalledExactlyOnceWith('failed')
  })

  it('does not count a slow start of the model as too slow', async () => {
    const transcriber = manual()
    transcriber.start()
    speak(transcriber, 1)
    transcriber.finish()
    await requests[0].fail('tooSlow')
    await requests[1].fail('tooSlow')
    expect(ports.onFailure).not.toHaveBeenCalled()
  })

  it('does not mind when only loading the model fails', async () => {
    const transcriber = manual()
    transcriber.start()
    await requests[0].fail('refused')
    speak(transcriber, 1)
    transcriber.finish()
    await requests[1].answer({ text: 'Hallo.' })
    expect(ports.onDone).toHaveBeenCalledOnce()
    expect(ports.onFailure).not.toHaveBeenCalled()
  })

  it('throws everything away on cancel', async () => {
    const transcriber = await warm()
    speak(transcriber, 10)
    transcriber.cancel()
    expect(requests[0].signal.aborted).toBe(true)
    await requests[0].answer({ text: 'zu spät' })
    speak(transcriber, 20)
    transcriber.retry()
    await vi.advanceTimersByTimeAsync(60_000)
    expect(requests).toHaveLength(1)
    for (const port of Object.values(ports)) expect(port).not.toHaveBeenCalled()
  })
})
