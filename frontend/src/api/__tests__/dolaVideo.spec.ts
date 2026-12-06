import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { fetchDolaVideoCapacity, submitDolaVideo } from '@/api/dolaVideo'

// dolaVideo.ts 只用到 client 的 buildGatewayUrl，其余（apiClient 拦截器等）这里不需要，
// 所以整个模块替换掉，同时把 URL 拼装规则留成真实实现供断言。
vi.mock('@/api/client', () => ({
  buildGatewayUrl: (path: string) => `/api/v1${path}`,
}))

/** 构造一个最小可用的 Response 替身。 */
function jsonResponse(body: unknown, init: { ok?: boolean; status?: number } = {}) {
  const status = init.status ?? 200
  return {
    ok: init.ok ?? status < 400,
    status,
    statusText: 'stub',
    json: async () => body,
  } as unknown as Response
}

function capacityBody(overrides: Record<string, unknown> = {}) {
  return {
    day: '2026-06-01',
    resets_at: '2026-06-02T00:00:00Z',
    models: [
      { model: 'dola-seedance-2.5', limit: 2, used: 1, remaining: 1, available: true },
      { model: 'dola-seedance-2.0', limit: 4, used: 4, remaining: 0, available: false },
    ],
    in_flight: 1,
    max_inflight: 3,
    submit_blocked: false,
    ...overrides,
  }
}

let fetchMock: ReturnType<typeof vi.fn>

beforeEach(() => {
  fetchMock = vi.fn()
  vi.stubGlobal('fetch', fetchMock)
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.clearAllMocks()
})

describe('fetchDolaVideoCapacity', () => {
  it('GETs the capacity route with a Bearer header and parses the payload', async () => {
    fetchMock.mockResolvedValue(jsonResponse(capacityBody()))

    const capacity = await fetchDolaVideoCapacity('sk-dola-1')

    expect(fetchMock).toHaveBeenCalledTimes(1)
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe('/api/v1/v1/videos/dola/capacity')
    expect(init.headers.Authorization).toBe('Bearer sk-dola-1')

    expect(capacity?.day).toBe('2026-06-01')
    expect(capacity?.models).toHaveLength(2)
    expect(capacity?.models[1]).toMatchObject({ model: 'dola-seedance-2.0', available: false, remaining: 0 })
    expect(capacity?.in_flight).toBe(1)
    expect(capacity?.max_inflight).toBe(3)
  })

  it('surfaces submit_blocked and its reason verbatim', async () => {
    fetchMock.mockResolvedValue(
      jsonResponse(capacityBody({ submit_blocked: true, submit_blocked_reason: '在飞任务已达上限 3' })),
    )

    const capacity = await fetchDolaVideoCapacity('sk-dola-1')

    expect(capacity?.submit_blocked).toBe(true)
    expect(capacity?.submit_blocked_reason).toBe('在飞任务已达上限 3')
  })

  // 关键行为：任何失败都降级为 null，而不是抛错。生成页不该因为额度查不到而崩。
  it.each([
    ['403 平台门禁', jsonResponse({ error: { message: 'nope' } }, { status: 403 })],
    ['404 未开通', jsonResponse({ error: { message: 'missing' } }, { status: 404 })],
    ['500 上游异常', jsonResponse({}, { status: 500 })],
    ['200 但结构不完整', jsonResponse({ unexpected: true })],
    ['200 且 body 为 null', jsonResponse(null)],
  ])('returns null without throwing on %s', async (_label, response) => {
    fetchMock.mockResolvedValue(response)

    await expect(fetchDolaVideoCapacity('sk-dola-1')).resolves.toBeNull()
  })

  it('returns null when the network call rejects', async () => {
    fetchMock.mockRejectedValue(new TypeError('Failed to fetch'))

    await expect(fetchDolaVideoCapacity('sk-dola-1')).resolves.toBeNull()
  })

  it('skips the request entirely for a blank API key', async () => {
    for (const key of ['', '   ', '\n']) {
      fetchMock.mockClear()
      await expect(fetchDolaVideoCapacity(key)).resolves.toBeNull()
    }
    expect(fetchMock).not.toHaveBeenCalled()
  })
})

describe('submitDolaVideo', () => {
  it('posts JSON to /v1/videos and returns the task object', async () => {
    fetchMock.mockResolvedValue(jsonResponse({ id: 'dola_1', status: 'queued', created: 1_700_000_000 }))

    const task = await submitDolaVideo('sk-dola-1', {
      model: 'dola-seedance-2.5',
      prompt: 'a cat surfing',
      size: '1280x720',
      seconds: 5,
    })

    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe('/api/v1/v1/videos')
    expect(init.method).toBe('POST')
    expect(init.headers['Content-Type']).toBe('application/json')
    expect(JSON.parse(init.body)).toEqual({
      model: 'dola-seedance-2.5',
      prompt: 'a cat surfing',
      size: '1280x720',
      seconds: 5,
    })
    expect(task.id).toBe('dola_1')
  })

  // 与提交路径的区分点：capacity 吞错，submit 必须把错误抛给表单去提示。
  it('throws with status and code from the error body', async () => {
    fetchMock.mockResolvedValue(
      jsonResponse({ error: { message: 'dola 额度已用尽', code: 'quota_exhausted' } }, { status: 400 }),
    )

    const error = await submitDolaVideo('sk-dola-1', {
      model: 'dola-seedance-2.5',
      prompt: 'x',
      size: '1280x720',
      seconds: 5,
    }).catch((e: unknown) => e)

    expect(error).toBeInstanceOf(Error)
    expect((error as Error).message).toBe('dola 额度已用尽')
    expect((error as { status: number }).status).toBe(400)
    expect((error as { code: string }).code).toBe('quota_exhausted')
  })

  it('falls back to statusText when the error body is not JSON', async () => {
    fetchMock.mockResolvedValue({
      ok: false,
      status: 502,
      statusText: 'Bad Gateway',
      json: async () => {
        throw new Error('not json')
      },
    } as unknown as Response)

    const error = await submitDolaVideo('sk-dola-1', {
      model: 'dola-seedance-2.5',
      prompt: 'x',
      size: '1280x720',
      seconds: 5,
    }).catch((e: unknown) => e)

    expect((error as Error).message).toBe('Bad Gateway')
    expect((error as { status: number }).status).toBe(502)
  })
})
