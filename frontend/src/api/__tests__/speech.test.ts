import { afterEach, expect, it, vi } from 'vitest'
import { recognizeSpeech } from '@/api/speech'
import { clearToken, getToken, setToken } from '@/lib/auth'

afterEach(() => {
  clearToken()
  vi.restoreAllMocks()
})

const signal = new AbortController().signal
const answers = (status: number, body: unknown) =>
  vi
    .spyOn(globalThis, 'fetch')
    .mockImplementation(async () =>
      body === null ? new Response('<html>', { status }) : Response.json(body, { status }),
    )

it('sends the audio as it is', async () => {
  const fetch = answers(200, { text: 'Hallo.', samples: 3, speech: true })
  const pcm = Int16Array.from([1, -2, 300])
  await expect(recognizeSpeech(pcm, 'de', true, signal)).resolves.toEqual({ text: 'Hallo.', samples: 3, speech: true })
  const [url, init] = fetch.mock.calls[0]
  expect(url).toMatch(/\/speech\/recognize\?language=de&final=1$/)
  expect(init?.headers).toMatchObject({ 'Content-Type': 'application/octet-stream' })
  expect(init?.signal).toBe(signal)
  expect(init?.body).toBeInstanceOf(Blob)
  expect(init?.body).toHaveProperty('size', 6)
})

it('leaves the language to the model on request', async () => {
  const fetch = answers(200, { text: '', samples: 0, speech: false })
  await recognizeSpeech(new Int16Array(0), 'auto', false, signal)
  expect(fetch.mock.calls[0][0]).toMatch(/\?language=&final=0$/)
})

it.each([
  [401, {}, 'signedOut', 0],
  [409, { code: 'speech_off' }, 'off', 0],
  [409, { code: 'speech_loading' }, 'again', 0],
  [429, { code: 'speech_busy', retry_after: 2 }, 'again', 2_000],
  [503, { code: 'speech_unavailable' }, 'again', 0],
  [502, null, 'again', 0],
  [504, { code: 'speech_too_slow' }, 'tooSlow', 0],
  [504, null, 'tooSlow', 0],
  [400, { code: 'speech_invalid' }, 'refused', 0],
  [413, null, 'refused', 0],
])('reads %i %j as "%s"', async (status, body, problem, wait) => {
  answers(status, body)
  await expect(recognizeSpeech(new Int16Array(1), 'de', false, signal)).rejects.toMatchObject({ problem, wait })
})

it('tries again when the session could only not be renewed at the moment', async () => {
  setToken('token')
  vi.spyOn(globalThis, 'fetch').mockImplementation(async input =>
    String(input).includes('/speech/') ? new Response('', { status: 401 }) : new Response('', { status: 503 }),
  )
  vi.useFakeTimers()
  const answer = expect(recognizeSpeech(new Int16Array(1), 'de', false, signal)).rejects.toMatchObject({
    problem: 'again',
  })
  await vi.advanceTimersByTimeAsync(60_000)
  await answer
  vi.useRealTimers()
  expect(getToken()).toBe('token')
})

it('passes a lost connection on', async () => {
  vi.spyOn(globalThis, 'fetch').mockRejectedValue(new TypeError('Failed to fetch'))
  await expect(recognizeSpeech(new Int16Array(1), 'de', false, signal)).rejects.toThrow(TypeError)
})
