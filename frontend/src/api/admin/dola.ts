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
  /** 非空表示更新已有账号（覆盖 cookie，沿用原设备身份） */
  account_id?: number;
  /** 浏览器登录态 cookie 串 */
  cookie: string;
  /** 账号显示名；新建时必填 */
  name?: string;
  /** 区域码，空则 HK */
  region?: string;
  /** 账号级代理，空则用平台级 */
  proxy_url?: string;
  /** 该账号所属分组 */
  group_ids?: number[];
}

/** 导入结果 */
export interface ImportDolaCookieResponse {
  account_id: number;
  /** true=新建，false=覆盖更新 */
  created: boolean;
  risk_state: DolaRiskState;
  /** 风控提示语（无风险时为空） */
  risk_note: string;
  /** 设备指纹由服务端生成 */
  device_generated: boolean;
  /** 已触发后台登录态探测 */
  probe_started: boolean;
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
