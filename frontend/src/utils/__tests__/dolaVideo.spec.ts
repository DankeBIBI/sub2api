import { afterEach, describe, expect, it } from 'vitest'

import {
  DOLA_VIDEO_DEFAULT_MODEL,
  DOLA_TASK_HISTORY_LIMIT,
  dolaModelTier,
  dolaRatioToSize,
  dolaTaskStorageKey,
  formatDolaElapsed,
  isDolaTerminalStatus,
  mergeTask,
  readStoredTasks,
  writeStoredTasks,
  type DolaVideoLocalTask,
} from '@/utils/dolaVideo'

function localTask(overrides: Partial<DolaVideoLocalTask> = {}): DolaVideoLocalTask {
  return {
    id: 'dola_abc123',
    model: 'dola-seedance-2.5',
    prompt: 'a cat surfing',
    apiKeyId: 7,
    created: 1_700_000_000,
    status: 'queued',
    ...overrides,
  }
}

afterEach(() => {
  localStorage.clear()
})

describe('dolaModelTier', () => {
  it('exposes 2.0 as a 5s-only tier and 2.5 with four durations', () => {
    // 与后端 builtinModelTiers 对齐：2.0 上游只透传 duration=5。
    expect(dolaModelTier('dola-seedance-2.0')?.durations).toEqual([5])
    expect(dolaModelTier('dola-seedance-2.5')?.durations).toEqual([5, 10, 15, 30])
  })

  it('offers the same three ratios for both models', () => {
    expect(dolaModelTier('dola-seedance-2.0')?.ratios).toEqual(['16:9', '9:16', '1:1'])
    expect(dolaModelTier('dola-seedance-2.5')?.ratios).toEqual(['16:9', '9:16', '1:1'])
  })

  it('defaults to the 2.5 model, which is part of the catalog', () => {
    expect(dolaModelTier(DOLA_VIDEO_DEFAULT_MODEL)).not.toBeNull()
  })

  it('returns null for an unknown model instead of guessing', () => {
    expect(dolaModelTier('dola-seedance-9.9')).toBeNull()
  })
})

describe('dolaRatioToSize', () => {
  it('maps each supported ratio to its OpenAI-form size', () => {
    expect(dolaRatioToSize('16:9')).toBe('1280x720')
    expect(dolaRatioToSize('9:16')).toBe('720x1280')
    expect(dolaRatioToSize('1:1')).toBe('1024x1024')
  })

  it('returns an empty string for an unsupported ratio', () => {
    expect(dolaRatioToSize('4:3')).toBe('')
  })
})

describe('isDolaTerminalStatus', () => {
  it('treats completed and failed as terminal', () => {
    expect(isDolaTerminalStatus('completed')).toBe(true)
    expect(isDolaTerminalStatus('failed')).toBe(true)
  })

  it('keeps queued and in_progress polling', () => {
    expect(isDolaTerminalStatus('queued')).toBe(false)
    expect(isDolaTerminalStatus('in_progress')).toBe(false)
  })

  it('keeps polling an unrecognized status rather than stalling silently', () => {
    // 上游新增状态时宁可多轮询一次，也不要让任务永远停在"生成中"。
    expect(isDolaTerminalStatus('something_new')).toBe(false)
  })
})

describe('formatDolaElapsed', () => {
  it('renders minutes and zero-padded seconds', () => {
    expect(formatDolaElapsed(1_700_000_000, 1_700_000_000 * 1000 + 125_000)).toBe('2m 05s')
  })

  it('switches to hours past 60 minutes', () => {
    expect(formatDolaElapsed(1_700_000_000, 1_700_000_000 * 1000 + 3_900_000)).toBe('1h 05m')
  })

  it('clamps a future timestamp to zero rather than showing negative time', () => {
    expect(formatDolaElapsed(1_700_000_000, 1_700_000_000 * 1000 - 60_000)).toBe('0m 00s')
  })

  it('renders a dash when created is missing', () => {
    expect(formatDolaElapsed(0, 1_700_000_000_000)).toBe('—')
  })
})

describe('mergeTask', () => {
  it('keeps the local prompt and apiKeyId, which the server never returns', () => {
    const merged = mergeTask(localTask(), {
      id: 'dola_abc123',
      model: 'dola-seedance-2.5',
      status: 'in_progress',
      created: 1_700_000_000,
    })

    expect(merged.prompt).toBe('a cat surfing')
    expect(merged.apiKeyId).toBe(7)
    expect(merged.status).toBe('in_progress')
  })

  it('flattens the failure message and clears stale error state on recovery', () => {
    const failed = mergeTask(localTask({ errorMessage: 'old' }), {
      id: 'dola_abc123',
      model: 'dola-seedance-2.5',
      status: 'failed',
      created: 1_700_000_000,
      error: { message: '额度用尽' },
    })
    expect(failed.errorMessage).toBe('额度用尽')

    const recovered = mergeTask(failed, {
      id: 'dola_abc123',
      model: 'dola-seedance-2.5',
      status: 'completed',
      created: 1_700_000_000,
      url: 'https://cdn.example/video.mp4',
    })
    expect(recovered.errorMessage).toBeUndefined()
    expect(recovered.url).toBe('https://cdn.example/video.mp4')
  })

  it('keeps the previously known size and seconds when the status response omits them', () => {
    const merged = mergeTask(localTask({ size: '1280x720', seconds: 10 }), {
      id: 'dola_abc123',
      model: 'dola-seedance-2.5',
      status: 'queued',
      created: 1_700_000_000,
    })

    expect(merged.size).toBe('1280x720')
    expect(merged.seconds).toBe(10)
  })
})

describe('task storage', () => {
  it('namespaces storage per user', () => {
    expect(dolaTaskStorageKey(42)).toBe('dola_video_tasks_42')
    expect(dolaTaskStorageKey(43)).not.toBe(dolaTaskStorageKey(42))
  })

  it('round-trips tasks through localStorage', () => {
    writeStoredTasks(42, [localTask()])
    expect(readStoredTasks(42)).toEqual([localTask()])
  })

  it('returns an empty list for a different user', () => {
    writeStoredTasks(42, [localTask()])
    expect(readStoredTasks(99)).toEqual([])
  })

  it('truncates to the history limit, keeping the newest entries', () => {
    const many = Array.from({ length: DOLA_TASK_HISTORY_LIMIT + 5 }, (_, i) =>
      localTask({ id: `dola_${i}` }),
    )
    writeStoredTasks(42, many)

    const stored = readStoredTasks(42)
    expect(stored).toHaveLength(DOLA_TASK_HISTORY_LIMIT)
    expect(stored[0].id).toBe('dola_0')
  })

  it('survives corrupted storage instead of throwing', () => {
    localStorage.setItem(dolaTaskStorageKey(42), '{not json')
    expect(readStoredTasks(42)).toEqual([])
  })

  it('drops entries without a usable task id', () => {
    localStorage.setItem(
      dolaTaskStorageKey(42),
      JSON.stringify([{ id: 'dola_ok' }, { model: 'dola-seedance-2.5' }, null]),
    )

    const stored = readStoredTasks(42)
    expect(stored).toHaveLength(1)
    expect(stored[0].id).toBe('dola_ok')
  })
})
