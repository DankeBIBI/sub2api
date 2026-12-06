/**
 * dola 视频生成的纯逻辑：模型档位、画幅映射、耗时格式化、任务本地存储。
 *
 * 刻意做成不依赖 Vue / 网络的纯函数，便于单测。
 */

import type { DolaVideoStatus, DolaVideoTask } from '@/api/dolaVideo'

/**
 * dola 模型的档位。
 *
 * KNOWN LIMITATION（前端硬编码）：
 * 唯一能给出这些档位的后端接口是 `GET /admin/settings/model-tiers`，它挂在
 * admin 路由组上、需要管理员权限，普通用户调不了；而网关侧没有等价的
 * 「按 key 查视频模型档位」端点（/v1/images/batches/models 只服务 batch image）。
 * 因此这里按后端 `builtinModelTiers`（backend/internal/service/model_tiers.go）
 * 的内置值硬编码两份。
 *
 * 口径与后端逐条对齐，改这里之前请先确认 model_tiers.go 是否也改了：
 *   - dola-seedance-2.0：上游只透传 duration=5，所以只有 5s 一档
 *   - dola-seedance-2.5：5 / 10 / 15 / 30
 *   - 两个模型都只出 720p，resolutions 仅是价档，不透传上游
 *   - 画幅 16:9 / 9:16 / 1:1
 *   - reference_mode 恒为 none（参考资产上传结构未验证）
 *
 * 管理员在后台改档位后这里不会自动跟随，属于已知取舍。
 */
export interface DolaVideoModelTier {
  model: string
  /** 可选时长（秒），升序 */
  durations: number[]
  /** 可选画幅比例 */
  ratios: string[]
}

export const DOLA_VIDEO_MODEL_TIERS: readonly DolaVideoModelTier[] = [
  { model: 'dola-seedance-2.0', durations: [5], ratios: ['16:9', '9:16', '1:1'] },
  { model: 'dola-seedance-2.5', durations: [5, 10, 15, 30], ratios: ['16:9', '9:16', '1:1'] },
] as const

/** 默认选中的模型：能力最全的那一档。 */
export const DOLA_VIDEO_DEFAULT_MODEL = 'dola-seedance-2.5'

/**
 * 画幅比例 → OpenAI 形态的 size。
 *
 * 与后端 dolaRatioFromSize（handler/dola_video.go）逐行对齐：
 * 1280x720 → 16:9、720x1280 → 9:16、1024x1024 → 1:1。
 * 两个模型都只出 720p，所以横屏用 1280x720。
 */
const RATIO_TO_SIZE: Record<string, string> = {
  '16:9': '1280x720',
  '9:16': '720x1280',
  '1:1': '1024x1024',
}

/** 取某模型的档位；未知模型返回 null（调用方负责提示，不静默兜底）。 */
export function dolaModelTier(model: string): DolaVideoModelTier | null {
  return DOLA_VIDEO_MODEL_TIERS.find((tier) => tier.model === model) ?? null
}

/** 把画幅比例翻成提交用的 size；未知比例返回 ''，由调用方拦截。 */
export function dolaRatioToSize(ratio: string): string {
  return RATIO_TO_SIZE[ratio] ?? ''
}

/** 状态是否已终结（成功或失败都算，之后不必再轮询）。 */
export function isDolaTerminalStatus(status: DolaVideoStatus): boolean {
  return status === 'completed' || status === 'failed'
}

/**
 * 格式化已耗时。
 *
 * 只到分钟级：dola 出片要 2-3 分钟，秒级跳动只会让列表不停重排。
 */
export function formatDolaElapsed(createdUnixSeconds: number, nowMs: number): string {
  if (!createdUnixSeconds || createdUnixSeconds <= 0) return '—'
  const elapsedMs = Math.max(0, nowMs - createdUnixSeconds * 1000)
  const totalSeconds = Math.floor(elapsedMs / 1000)
  const minutes = Math.floor(totalSeconds / 60)
  const seconds = totalSeconds % 60
  if (minutes < 60) return `${minutes}m ${String(seconds).padStart(2, '0')}s`
  const hours = Math.floor(minutes / 60)
  return `${hours}h ${String(minutes % 60).padStart(2, '0')}m`
}

/**
 * 页面挂载时用于撑起列表的时间基准。
 *
 * 只在挂载 / 手动刷新时取一次，不做成每秒跳动的时钟 —— 生成要 2-3 分钟，
 * 秒级刷新既没有信息量，又会让整张列表不停重排。
 */
export function nowMs(): number {
  return Date.now()
}

/** 本地记录的任务：服务端快照 + 提交时我们自己知道的 prompt。 */
export interface DolaVideoLocalTask {
  /** 服务端任务 id */
  id: string
  model: string
  /** 提交时的 prompt 快照；服务端任务对象不回传 prompt */
  prompt: string
  /** 提交时用的 API Key id —— 轮询和下载都要用同一把 key */
  apiKeyId: number
  /** 提交时的 unix 秒 */
  created: number
  status: DolaVideoStatus
  size?: string
  seconds?: number
  duration_seconds?: number
  url?: string
  errorMessage?: string
}

/** 本地存储的 key。按用户 id 分桶，避免共用浏览器时串号。 */
export function dolaTaskStorageKey(userId: number): string {
  return `dola_video_tasks_${userId}`
}

/** 最多保留多少条本地任务记录。 */
export const DOLA_TASK_HISTORY_LIMIT = 50

/**
 * 把服务端任务对象合并进本地记录。
 *
 * prompt / apiKeyId 服务端不回，只能沿用本地已有的值；
 * 失败时把 error.message 摊平成 errorMessage 供列表直接展示。
 */
export function mergeTask(
  existing: DolaVideoLocalTask,
  task: DolaVideoTask,
): DolaVideoLocalTask {
  return {
    ...existing,
    model: task.model || existing.model,
    status: task.status,
    size: task.size || existing.size,
    seconds: task.seconds ?? existing.seconds,
    duration_seconds: task.duration_seconds ?? existing.duration_seconds,
    url: task.url || existing.url,
    errorMessage: task.status === 'failed' ? (task.error?.message || '') : undefined,
  }
}

/**
 * 读本地任务列表。
 *
 * 存储损坏（别人写的、版本不兼容的、手工改过的）一律当作空列表：
 * 任务记录只是缓存，丢了重新提交即可，不值得因此让整个页面打不开。
 */
export function readStoredTasks(userId: number): DolaVideoLocalTask[] {
  try {
    const raw = localStorage.getItem(dolaTaskStorageKey(userId))
    if (!raw) return []
    const parsed = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    return parsed.filter(
      (item): item is DolaVideoLocalTask =>
        !!item && typeof item === 'object' && typeof item.id === 'string' && item.id !== '',
    )
  } catch {
    return []
  }
}

/** 写本地任务列表；超出上限时丢掉最旧的记录。 */
export function writeStoredTasks(userId: number, tasks: DolaVideoLocalTask[]): void {
  try {
    const trimmed = tasks.slice(0, DOLA_TASK_HISTORY_LIMIT)
    localStorage.setItem(dolaTaskStorageKey(userId), JSON.stringify(trimmed))
  } catch {
    // 隐私模式 / 配额满：缓存写不进去不影响主流程，忽略。
  }
}
