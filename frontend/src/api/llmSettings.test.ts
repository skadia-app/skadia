import { afterEach, describe, expect, it, vi } from 'vitest'
import { clearToken, setToken } from '@/lib/auth'
import { deleteLLMModelEval, runLLMEval, saveLLMRole, waiveLLMEval } from './llmSettings'

const progress = {
  type: 'progress',
  role: 'vision',
  case_id: 'test',
  finished: 0,
  total: 1,
  attempts: 1,
  phase: 'running',
}
const report = {
  status: 'failed',
  completed: true,
  suite_case_count: 1,
  failed_cases: ['test'],
  cases: [{ id: 'test', passed: false, failures: ['private'] }],
}
const terminal = JSON.stringify({ type: 'result', report })
const revision = '9007199254740993'
function evaluate(onProgress = vi.fn(), signal = new AbortController().signal) {
  return runLLMEval('vision', { revision, rpm: 5, signal, onProgress })
}
function stream() {
  let sender!: ReadableStreamDefaultController<Uint8Array>
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      sender = controller
    },
  })
  vi.spyOn(globalThis, 'fetch').mockResolvedValue(
    new Response(body, { headers: { 'Content-Type': 'application/x-ndjson' } }),
  )
  return sender
}
const encode = (text: string) => new TextEncoder().encode(text)
afterEach(() => {
  clearToken()
  vi.restoreAllMocks()
})

describe('LLM evaluations', () => {
  it('handles heartbeats and split UTF-8 before the result and sends one authenticated request', async () => {
    setToken('test-token')
    const sender = stream()
    const onProgress = vi.fn()
    const result = evaluate(onProgress)
    for (const byte of encode('\n' + JSON.stringify({ ...progress, case_id: 'é' }) + '\r\n\n'))
      sender.enqueue(Uint8Array.of(byte))
    await vi.waitFor(() => expect(onProgress).toHaveBeenCalledWith({ ...progress, case_id: 'é' }))
    sender.enqueue(encode(terminal + '\n'))
    sender.close()
    expect(await result).toMatchObject({ status: 'failed', completed: true, failed_cases: ['test'] })
    expect(fetch).toHaveBeenCalledOnce()
    expect(fetch).toHaveBeenCalledWith(
      '/api/v1/admin/llm-config/vision/eval',
      expect.objectContaining({
        method: 'POST',
        headers: expect.objectContaining({ Authorization: 'Bearer test-token', Accept: 'application/x-ndjson' }),
        body: expect.any(String),
        signal: expect.any(AbortSignal),
      }),
    )
    expect(JSON.parse(String(vi.mocked(fetch).mock.calls[0][1]?.body))).toEqual({ revision, rpm: 5 })
  })

  it('accepts a legacy JSON result without sending another request and suppresses legacy technical details', async () => {
    const send = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(Response.json(report))
      .mockResolvedValueOnce(Response.json({ status: 'failed', completed: true, error: 'private' }))
    expect(await evaluate()).toMatchObject({ status: 'failed', completed: true })
    await expect(evaluate()).rejects.toThrow()
    expect(send).toHaveBeenCalledTimes(2)
  })

  it.each([
    ['no terminal event', JSON.stringify(progress) + '\n'],
    ['unterminated result', terminal],
    ['missing cases', JSON.stringify({ type: 'result', report: { ...report, cases: [] } }) + '\n'],
    ['second result', terminal + '\n' + terminal + '\n'],
    ['truncated JSON', terminal.slice(0, -1)],
    ['invalid report', JSON.stringify({ type: 'result', report: { status: 'passed', completed: false } })],
    ['foreign role', JSON.stringify({ ...progress, role: 'other' }) + '\n' + terminal + '\n'],
    ['oversized line', ' '.repeat(262145) + terminal + '\n'],
    ['invalid UTF-8', Uint8Array.of(0xff, 10)],
  ])('stops on %s', async (_, payload) => {
    const sender = stream()
    sender.enqueue(typeof payload === 'string' ? encode(payload) : payload)
    sender.close()
    await expect(evaluate()).rejects.toThrow()
    expect(fetch).toHaveBeenCalledOnce()
  })

  it('does not retry after a network failure between events', async () => {
    const sender = stream()
    const onProgress = vi.fn()
    const result = evaluate(onProgress)
    sender.enqueue(encode(JSON.stringify(progress) + '\n'))
    await vi.waitFor(() => expect(onProgress).toHaveBeenCalledOnce())
    sender.error(new Error('disconnected'))
    await expect(result).rejects.toThrow('disconnected')
    expect(fetch).toHaveBeenCalledOnce()
  })

  it('retains a structured interruption without copying provider data', async () => {
    const sender = stream()
    sender.enqueue(
      encode(
        JSON.stringify({
          type: 'result',
          report: {
            status: 'interrupted',
            completed: false,
            code: 'rate_limited',
            retry_after_s: 7,
            cases: [{ id: 'test', failures: ['private'] }],
          },
        }) + '\n',
      ),
    )
    sender.close()
    const result = await evaluate()
    expect(result).toMatchObject({ status: 'interrupted', code: 'rate_limited', retry_after_s: 7 })
    expect(JSON.stringify(result)).not.toContain('private')
  })

  it.each(['abort', 'logout'])('stops a pending read on %s', async mode => {
    const ctrl = new AbortController()
    const sender = stream()
    const onProgress = vi.fn()
    const result = evaluate(onProgress, ctrl.signal)
    sender.enqueue(encode(JSON.stringify(progress) + '\n'))
    await vi.waitFor(() => expect(onProgress).toHaveBeenCalled())
    if (mode === 'abort') ctrl.abort()
    else clearToken()
    await expect(result).rejects.toThrow()
  })

  it('passes the revision for each mutation and never replays it after refresh', async () => {
    const token = 'header.' + btoa(JSON.stringify({ sub: 'tester', iat: 1 })) + '.signature'
    setToken(token)
    const request = vi
      .spyOn(globalThis, 'fetch')
      .mockImplementation(async path =>
        String(path).endsWith('/auth/refresh') ? Response.json({ token }) : new Response(null, { status: 401 }),
      )
    const results = await Promise.allSettled([
      evaluate(),
      saveLLMRole('vision', {
        revision,
        backend_type: 'ollama',
        api_key_state: 'unchanged',
        enabled: true,
        reasoning_effort: null,
      }),
      waiveLLMEval('vision', 'reviewed', revision),
      deleteLLMModelEval('tool_agent', 'alternate', revision),
    ])
    expect(results.every(result => result.status === 'rejected')).toBe(true)
    const writes = request.mock.calls.filter(([url]) => String(url).includes('/llm-config/'))
    expect(writes).toHaveLength(4)
    for (const [url, init] of writes) {
      if (init?.method === 'DELETE') expect(String(url)).toContain('revision=' + revision)
      else expect(JSON.parse(String(init?.body)).revision).toBe(revision)
    }
  })
})
