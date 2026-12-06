/**
 * dola 视频生成 API（普通用户侧）。
 *
 * 认证说明：/v1/videos* 挂在网关（gateway）路由组上，走的是 **API Key 认证**
 * （middleware.APIKeyAuthMiddleware），不是网页会话 JWT。因此这里不能复用
 * `apiClient`（它的 baseURL 是 /api/v1，且拦截器会用 localStorage 里的
 * auth_token 覆盖 Authorization）。与 BatchImageGuideView 一致，这里用
 * `buildGatewayUrl` + 用户自己的 API Key 发请求。
 *
 * 端点均已存在于后端（backend/internal/server/routes/gateway.go）：
 *   POST /v1/videos
 *   GET  /v1/videos/{id}
 *   GET  /v1/videos/{id}/content
 */

import { buildGatewayUrl } from './client'

/** 任务状态。取值与 OpenAI Videos API 对齐。 */
export type DolaVideoStatus = 'queued' | 'in_progress' | 'completed' | 'failed' | string

/** 提交请求体（JSON 形态即可，dola 不支持参考图 / 参考视频）。 */
export interface DolaVideoSubmitRequest {
  model: string
  prompt: string
  /** 形如 "1280x720"；后端会吸附到最接近的画幅比例。 */
  size: string
  /** 时长（秒）。后端同时接受 number 与 "5s" 字符串，统一发 number。 */
  seconds: number
}

/**
 * 任务对象。后端 dolaVideoObject 的字段与 OpenAI 保持一致：
 * created 是 unix 秒；completed 才会带 url；failed 才会带 error。
 * 注意：后端**没有**返回 progress / completed_at，本地按 created 自己算耗时。
 */
export interface DolaVideoTask {
  id: string
  object?: string
  model: string
  status: DolaVideoStatus
  /** unix 秒 */
  created: number
  size?: string
  /** 请求的时长（秒） */
  seconds?: number
  /** 产物实际时长（秒） */
  duration_seconds?: number
  /** 仅 completed 时返回：上游签名直链，可直接给 <video> 播放 */
  url?: string
  /** 仅 failed 时返回 */
  error?: {
    type?: string
    message?: string
  }
  /**
   * dola 额度信息。非 OpenAI 字段，由后端额外挂载。
   * 后端查询失败时**整个字段缺失**（而不是给一个全 0 的假额度）——
   * 给「今天 0 次」比不给更糟，用户会以为额度真用完而不再尝试。
   */
  dola_capacity?: DolaVideoCapacity
}

/**
 * dola 剩余容量。口径 = 调用方有权限使用的全部 dola 账号的剩余额度之和，
 * 即「我还能生成几次」，而不是管理员视角的「某个账号还剩几次」。
 *
 * 端点不返回账号 id / cookie / 单账号余量：那些是平台运营信息，
 * 按账号粒度暴露等于泄漏账号池结构。
 */
export interface DolaModelCapacity {
  /** 对外模型名，如 dola-seedance-2.5 */
  model: string
  /** 单账号每日上限（seedance_v2.0=4，v2.5=2） */
  limit: number
  /** 当日已用 */
  used: number
  /** 当日剩余 */
  remaining: number
  /** 当前是否还能提交该模型 */
  available: boolean
}

export interface DolaVideoCapacity {
  /** 统计的 UTC 日期（YYYY-MM-DD），额度在 UTC 00:00 重置 */
  day: string
  /** 下次重置时刻（ISO8601） */
  resets_at: string
  /** 各模型的剩余额度 */
  models: DolaModelCapacity[]
  /** 当前已提交但未结算的任务数 */
  in_flight: number
  /** 同时在飞的上限 */
  max_inflight: number
  /** true 表示这次提交大概率会被闸门或额度拒绝 */
  submit_blocked: boolean
  /** 人类可读的阻塞原因（后端直出中文，可直接展示） */
  submit_blocked_reason?: string
}

async function parseDolaVideoError(response: Response): Promise<Error> {
  try {
    const body = await response.json()
    const message = body?.error?.message || body?.message || response.statusText
    const error = new Error(message)
    ;(error as unknown as { status: number }).status = response.status
    ;(error as unknown as { code: string | number }).code = body?.error?.code || response.status
    return error
  } catch {
    const error = new Error(response.statusText || `HTTP ${response.status}`)
    ;(error as unknown as { status: number }).status = response.status
    return error
  }
}

function authHeaders(apiKey: string, extra?: HeadersInit): HeadersInit {
  return {
    Authorization: `Bearer ${apiKey}`,
    ...extra,
  }
}

/** 提交一个 dola 视频任务，立即返回 queued / in_progress 的任务对象。 */
export async function submitDolaVideo(
  apiKey: string,
  payload: DolaVideoSubmitRequest,
): Promise<DolaVideoTask> {
  const response = await fetch(buildGatewayUrl('/v1/videos'), {
    method: 'POST',
    headers: authHeaders(apiKey, { 'Content-Type': 'application/json' }),
    body: JSON.stringify(payload),
  })
  if (!response.ok) throw await parseDolaVideoError(response)
  return response.json()
}

/**
 * 查询任务状态。
 *
 * 每次调用会顺带推进一次上游轮询（后端没有后台 worker，客户端轮询是唯一的
 * 推进时机），所以调用频率要克制——见 utils/dolaVideo.ts 的轮询间隔常量。
 */
export async function getDolaVideoTask(
  apiKey: string,
  taskId: string,
): Promise<DolaVideoTask> {
  const response = await fetch(
    buildGatewayUrl(`/v1/videos/${encodeURIComponent(taskId)}`),
    { headers: authHeaders(apiKey) },
  )
  if (!response.ok) throw await parseDolaVideoError(response)
  return response.json()
}

/**
 * 读取成片内容。
 *
 * 后端这里 302 跳上游签名直链、不在网关中转。浏览器里的 <video> / <img> 无法
 * 携带 Authorization 头，所以正常播放优先用任务对象里的 `url` 字段；
 * 本函数用于「下载」这种必须自己发请求的场景。
 */
export async function getDolaVideoContent(apiKey: string, taskId: string): Promise<Blob> {
  const response = await fetch(
    buildGatewayUrl(`/v1/videos/${encodeURIComponent(taskId)}/content`),
    { headers: authHeaders(apiKey) },
  )
  if (!response.ok) throw await parseDolaVideoError(response)
  return response.blob()
}

/** 把 Blob 存成文件并触发浏览器下载。 */
export function saveBlob(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = filename
  document.body.appendChild(link)
  link.click()
  document.body.removeChild(link)
  URL.revokeObjectURL(url)
}

/** dola 剩余容量的查询路径。与 /v1/videos 同组，走 API Key 认证。 */
const DOLA_VIDEO_CAPACITY_PATH = '/v1/videos/dola/capacity'

/**
 * 查询当前 API Key 的 dola 剩余出片容量。
 *
 * 任何失败都降级为 null：404（非 dola 分组 / 未开通）、403、5xx、网络抖动
 * 都只让容量区块消失，不打扰用户。宁可少显示一块信息，也不要在生成页
 * 抛错——额度查不到不等于不能生成。
 */
export async function fetchDolaVideoCapacity(apiKey: string): Promise<DolaVideoCapacity | null> {
  if (!apiKey.trim()) return null
  try {
    const response = await fetch(buildGatewayUrl(DOLA_VIDEO_CAPACITY_PATH), {
      headers: authHeaders(apiKey),
    })
    if (!response.ok) return null
    const capacity = (await response.json()) as DolaVideoCapacity
    // 后端查询失败时可能返回 200 但结构不完整，这里只接受带 day 的响应。
    return capacity && typeof capacity.day === 'string' ? capacity : null
  } catch {
    return null
  }
}

export const dolaVideoAPI = {
  submitDolaVideo,
  getDolaVideoTask,
  getDolaVideoContent,
  fetchDolaVideoCapacity,
  saveBlob,
}

export default dolaVideoAPI
