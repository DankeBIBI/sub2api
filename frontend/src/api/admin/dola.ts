/**
 * Dola 账号管理 API
 *
 * 形态要点：管理员只贴浏览器 cookie，设备指纹（device_id / web_id /
 * tea_uuid / web_tab_id）由服务端生成。让管理员去浏览器抓四个 19 位
 * 数字既不现实也容易出错。
 */

import { apiClient } from "../client";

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

export const dolaAdminAPI = {
  importDolaCookie,
  checkDolaAccount,
  getDolaBridge,
  updateDolaBridge,
  testDolaBridge,
};

export default dolaAdminAPI;
