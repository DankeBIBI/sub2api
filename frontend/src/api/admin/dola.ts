/**
 * Dola 账号管理 API
 *
 * 形态要点：管理员只贴浏览器 cookie，设备指纹（device_id / web_id /
 * tea_uuid / web_tab_id）由服务端生成。让管理员去浏览器抓四个 19 位
 * 数字既不现实也容易出错。
 */

import { apiClient } from "../client";
import type { PaginatedResponse } from "@/types";

/** 风控态：clean=干净 / risk_controlled=风控（生成必被拒）/ unknown=无法判定 */
export type DolaRiskState = "clean" | "risk_controlled" | "unknown";

/** 导入 / 更新 dola 账号的请求 */
export interface ImportDolaCookieRequest {
  /**
   * 待导入的 cookie 列表；多条 = 多个账号。
   *
   * 与 image2api 一致：**只有 cookie 是必填项**，其余留空由服务端决定
   * （名字自动编号、区域默认 HK、代理用平台级、分组自动解析、
   * 设备指纹服务端生成）。
   */
  cookies?: string[];
  /** 单条导入的兼容字段，也是 image2api 的原始字段名 */
  cookie?: string;
  /** 新账号显示名前缀；留空则用 "Dola" */
  name_prefix?: string;
  /** 单条导入时的账号显示名；留空则自动编号 */
  name?: string;
  /** 区域码；留空则 HK */
  region?: string;
  /** 账号级代理；留空则用平台级 */
  proxy_url?: string;
  /** 账号所属分组；留空则服务端自动解析 */
  group_ids?: number[];
  /** 非空表示更新该账号（覆盖 cookie，沿用原设备身份） */
  account_id?: number;
}

/** 单条 cookie 的导入明细 */
export interface DolaImportItem {
  /** 该条在请求里的序号（从 0 开始） */
  index: number;
  /** 最终落库的账号显示名 */
  name: string;
  /** 账号 id；本条失败时为 0 */
  account_id: number;
  /** true=新建，false=覆盖更新 */
  created: boolean;
  /** 本条是否成功 */
  success: boolean;
  risk_state: DolaRiskState;
  /** 风控提示语（无风险时为空） */
  risk_note: string;
  /** 本条失败原因（成功时为空） */
  error: string;
  /** cookie 脱敏预览，便于核对行与号的对应关系 */
  preview: string;
}

/** 导入结果 */
export interface ImportDolaCookieResponse {
  /** 有效 cookie 条数 */
  total: number;
  succeeded: number;
  failed: number;
  /** 逐条明细，顺序与请求一致 */
  items: DolaImportItem[];
  /** 设备指纹由服务端生成 */
  device_generated: boolean;
  /** 已触发后台登录态探测 */
  probe_started: boolean;
  /** 本次实际绑定的分组 */
  group_ids?: number[];
  /** 服务端自动选中的分组说明（仅自动解析时回填） */
  group_name?: string;
}

/** 账号检测结果 */
export interface DolaCheckResult {
  /** 登录态探测是否通过 */
  logged_in: boolean;
  /** 是否可用于生成（登录 + 非风控） */
  usable: boolean;
  /** 今日剩余额度，-1 表示未解析到 */
  remaining_quota: number;
  risk_state: DolaRiskState;
  risk_note: string;
  /** 补充说明（如探测失败原因） */
  note: string;
}

/** 签名桥配置 */
export interface DolaBridgeSettings {
  url: string;
  enabled: boolean;
  note: string;
}

/** 桥连通性测试结果 */
export interface DolaBridgeTestResult {
  ok: boolean;
  message: string;
}

/** 导入或更新一个 dola 账号 */
export async function importDolaCookie(
  payload: ImportDolaCookieRequest,
): Promise<ImportDolaCookieResponse> {
  const { data } = await apiClient.post<ImportDolaCookieResponse>(
    "/admin/accounts/dola/import-cookie",
    payload,
  );

  return data;
}

/** 对一个 dola 账号做登录态探测 */
export async function checkDolaAccount(
  accountId: number,
): Promise<DolaCheckResult> {
  const { data } = await apiClient.post<DolaCheckResult>(
    `/admin/accounts/${accountId}/dola/check`,
  );

  return data;
}

/** 读取签名桥配置 */
export async function getDolaBridge(): Promise<DolaBridgeSettings> {
  const { data } = await apiClient.get<DolaBridgeSettings>(
    "/admin/settings/dola-bridge",
  );

  return data;
}

/** 保存签名桥配置（空 url 表示关闭桥，回到本地签名） */
export async function updateDolaBridge(
  url: string,
): Promise<DolaBridgeSettings> {
  const { data } = await apiClient.put<DolaBridgeSettings>(
    "/admin/settings/dola-bridge",
    { url },
  );

  return data;
}

/** 测试签名桥连通性 */
export async function testDolaBridge(): Promise<DolaBridgeTestResult> {
  const { data } = await apiClient.post<DolaBridgeTestResult>(
    "/admin/settings/dola-bridge/test",
  );

  return data;
}

// ==================== 后台集中管理：视频任务 ====================

/**
 * dola 视频任务状态。取值与 OpenAI Videos API 对齐。
 *
 * failed 是管理员排查的主入口：失败任务带 last_error_message，
 * 直接写明是 cookie 失效、时长不支持还是额度用尽。
 */
export type DolaTaskStatus =
  | "queued"
  | "in_progress"
  | "completed"
  | "failed";

/** 后台任务列表的一行 */
export interface DolaAdminTask {
  /** 任务 id（对外 job id，/v1/videos/{id} 用的那个） */
  task_id: string;
  /** 提交者用户 id */
  user_id: number;
  /** 计费归属的 API Key id；null 表示提交时未记录 */
  api_key_id: number | null;
  /** 实际建会话的 dola 账号 id */
  account_id: number;
  /** 所属分组 id */
  group_id: number | null;
  /** 对外模型名，如 dola-seedance-2.5 */
  model: string;
  /** 映射后的上游模型键，如 seedance_v2.5 */
  upstream_model: string;
  status: DolaTaskStatus;
  /** 提示词预览（后端截断至 200 字符） */
  prompt_preview: string;
  /** 提示词完整字符数；需要全文时用列表页的详情弹窗 */
  prompt_length: number;
  /** 画幅比例，如 16:9 */
  ratio: string;
  /** 提交时请求的时长（秒） */
  duration_seconds: number;
  /** 出片实际时长（秒）；未出片时为 0 */
  output_duration: number;
  /** 实际出片宽 */
  width: number;
  /** 实际出片高 */
  height: number;
  /** 出片尺寸标签，如 720p */
  size: string;
  /** 提交后上游回报的剩余额度；-1 表示未知 */
  remaining_quota: number;
  /** 失败原因原文；成功时为空串 */
  last_error_message: string;
  /** 连续轮询失败次数 */
  poll_failures: number;
  /** 是否已计费 */
  billed: boolean;
  /** 计费是否已冲正（退款） */
  reversed: boolean;
  /** 计费分辨率档位快照，如 720p */
  billing_resolution: string;
  /** 提交时刻（unix 毫秒，定价锚点） */
  created_at_unix_milli: number;
  /** ISO8601 落库创建时间 */
  created_at: string;
  /** ISO8601 出片完成时间；未完成时为空串 */
  completed_at: string;
}

/** 任务列表查询参数 */
export interface DolaTaskListParams {
  page?: number;
  page_size?: number;
  /** 状态精确过滤 */
  status?: DolaTaskStatus | string;
  user_id?: number;
  account_id?: number;
  api_key_id?: number;
  group_id?: number;
  model?: string;
  /** 在 task_id / prompt / conversation_id / vid 上模糊匹配 */
  q?: string;
  /** 计费状态过滤；不传表示不限 */
  billed?: boolean;
  /** 冲正状态过滤；不传表示不限 */
  reversed?: boolean;
  /** 起始时刻（ISO8601）；与 end_time 构成左闭右开区间 */
  start_time?: string;
  /** 结束时刻（ISO8601，不含） */
  end_time?: string;
}

/**
 * 分页查询 dola 视频任务。
 *
 * 与「使用记录 → 错误请求」互补：那里记的是网关层错误（HTTP 500 等），
 * 这里记的是业务终态 —— 一条 failed 任务可能 HTTP 层是 200（提交已受理，
 * 上游随后失败），只查错误日志会漏掉它。
 */
export async function listDolaTasks(
  params: DolaTaskListParams,
): Promise<PaginatedResponse<DolaAdminTask>> {
  const { data } = await apiClient.get<
    PaginatedResponse<DolaAdminTask>
  >("/admin/dola/tasks", { params });

  return data;
}

// ==================== 后台集中管理：额度概览 ====================

/** 单个 dola 账号的当日额度（管理员视角） */
export interface DolaAdminAccountCapacity {
  account_id: number;
  account_name: string;
  /**
   * 恒为 true：明细只列可用账号。
   * 保留它是为了让前端不必推断「列表里的每行都可用」这个不变量。
   */
  ready: boolean;
  /**
   * 当日用量统计失败 —— used/limit/remaining 均不可信。
   *
   * 这条对管理员至关重要：看到「用了 0 点」就判定「额度充足」是错的，
   * 真相可能是查询本身失败了。展示层必须把它与「真的是 0」区分开。
   */
  stats_failed: boolean;
  /** 当日已消耗的共享池点数 */
  used: number;
  /** 该账号当日共享池总点数 */
  limit: number;
  /** 剩余点数，不会为负 */
  remaining: number;
  /** 今天已用尽，提交路径会跳过该账号 */
  exhausted: boolean;
  /** 各上游模型当日已生成条数（键为上游模型键，如 seedance_v2.5） */
  by_model: Record<string, number>;
}

/** 管理员视角的 dola 当日额度概览 */
export interface DolaAdminCapacityOverview {
  /** 统计的 UTC 日期（YYYY-MM-DD） */
  day: string;
  /** 下次重置时刻（ISO8601） */
  resets_at: string;
  /** 平台级池里的 dola 账号总数（含不可用的） */
  total_accounts: number;
  /**
   * 其中当前真正能用的数量。
   *
   * 单独存在是因为它和额度是两种完全不同的故障：「ready=0」意味着
   * cookie 全过期了（要重新导入），而「remaining=0」只是今天用完了。
   * 只看总点数分不出这两者。
   */
  ready_accounts: number;
  /**
   * 当前不可用（cookie 过期 / 状态停用 / 设备指纹缺失）的账号 id。
   *
   * 明细表只列可用账号，但管理员要靠这个知道「该去重新导入哪个号的
   * cookie」—— 不给 id 就只能自己逐个点进账号管理页比对。
   */
  not_ready_account_ids: number[];
  total_points: number;
  used_points: number;
  remaining_points: number;
  /**
   * 统计失败的账号数。大于 0 时 used_points / remaining_points 只是**下界**
   * 而不是确切值，展示层必须提示。
   */
  stats_failed_accounts: number;
  /** 逐账号明细（只有 ready 的账号才在这列表里） */
  accounts: DolaAdminAccountCapacity[];
}

/**
 * 拉取 dola 当日额度概览。
 *
 * group_id 不传即按平台级池统计（与用户侧口径一致）。
 */
export async function getDolaCapacityOverview(
  groupId?: number,
): Promise<DolaAdminCapacityOverview> {
  const { data } = await apiClient.get<DolaAdminCapacityOverview>(
    "/admin/dola/capacity-overview",
    { params: groupId ? { group_id: groupId } : {} },
  );

  return data;
}

// 后端另有 GET /admin/dola/tasks/by-ids（按 id 批量取），供「错误日志 → 关联任务」
// 这类脚本化下钻使用。它在当前页面没有 UI 入口，因此**刻意不在此导出前端函数**：
// 导出一个没人调用的函数只会让人误以为页面上有对应功能。
// 真要接 UI 时，在这里补上 listDolaTasksByIds 即可。

export const dolaAdminAPI = {
  importDolaCookie,
  checkDolaAccount,
  getDolaBridge,
  updateDolaBridge,
  testDolaBridge,
  listDolaTasks,
};

export default dolaAdminAPI;
