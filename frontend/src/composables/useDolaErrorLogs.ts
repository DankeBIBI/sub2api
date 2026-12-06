/**
 * useDolaErrorLogs —— dola 调用错误列表的状态与加载。
 *
 * 数据源是 ops 的 ops_error_logs，查询时**锁死 platform=dola**。
 * 与 useDolaTaskList 并列抽离，两者互不依赖：任务表记业务终态，
 * 错误表记网关层错误，一条 failed 任务可能 HTTP 层是 200（提交已受理，
 * 上游随后失败），只查其中一张都会漏。
 */

import { computed, ref, watch, type Ref } from "vue";
import { useI18n } from "vue-i18n";
import { listErrorLogs, type OpsErrorLog } from "@/api/admin/ops";
import {
  getConfiguredTableDefaultPageSize,
  getConfiguredTablePageSizeOptions,
} from "@/utils/tablePreferences";
import { DOLA_MAX_PAGE_SIZE } from "./useDolaTaskList";
import { useAppStore } from "@/stores";

/** 错误列表可见列：过滤掉与 dola 无关的宽字段。 */
const ERROR_COLUMN_KEYS = [
  "created_at",
  "platform",
  "type",
  "phase",
  "status",
  "message",
  "user",
  "api_key",
  "endpoint",
];

/** 时间区间形态：与页面上的 timeRange computed 对齐。 */
interface TimeRange {
  start?: string;
  end?: string;
}

export function useDolaErrorLogs(timeRange: Ref<TimeRange>, rangeDays: Ref<string>) {
  const { t } = useI18n();
  const appStore = useAppStore();

  const errorRows = ref<OpsErrorLog[]>([]);
  const errorTotal = ref(0);
  /** 错误总数是否已拉取过：未拉过时角标不显示，避免「0」被误读成「无错误」。 */
  const errorCountLoaded = ref(false);
  const errorLoading = ref(false);
  const errorPage = ref(1);
  const errorPageSize = ref(getConfiguredTableDefaultPageSize());
  const selectedErrorId = ref<number | null>(null);
  const showErrorModal = ref(false);
  const errorFilters = ref<{ phase: string }>({ phase: "" });

  const errorColumnKeys = ERROR_COLUMN_KEYS;

  /**
   * 翻页器的每页条数选项（与任务列表同口径）。
   *
   * 不复用任务列表的 computed：两个 composable 刻意不互相引用（它们并行、
   * 互不依赖），共用一个 DOLA_MAX_PAGE_SIZE 常量已经够了。
   */
  const pageSizeOptions = computed(() =>
    getConfiguredTablePageSizeOptions().filter(
      (size) => size <= DOLA_MAX_PAGE_SIZE,
    ),
  );

  const loadErrors = async () => {
    errorLoading.value = true;
    try {
      const { start, end } = timeRange.value;
      const resp = await listErrorLogs({
        page: errorPage.value,
        page_size: errorPageSize.value,
        // 关键：锁死 platform=dola，否则这里会列出全平台错误。
        platform: "dola",
        view: "all",
        phase: errorFilters.value.phase || undefined,
        start_time: start,
        end_time: end,
        sort_by: "created_at",
        sort_order: "desc",
      });
      errorRows.value = resp.items;
      errorTotal.value = resp.total;
      errorCountLoaded.value = true;
    } catch (error) {
      console.error("Failed to load dola errors:", error);
      appStore.showError(t("admin.dolaConsole.loadErrorsFailed"));
    } finally {
      errorLoading.value = false;
    }
  };

  /**
   * 预取错误总数（只为了页签角标）。
   *
   * 用 page_size=1：角标只需要 total，拉整页数据纯属浪费。
   * 失败时静默 —— 角标是锦上添花，不该因为它拉不到就让整页报红。
   */
  const prefetchErrorCount = async () => {
    if (errorCountLoaded.value) {
      return;
    }

    try {
      const { start, end } = timeRange.value;
      const resp = await listErrorLogs({
        page: 1,
        page_size: 1,
        platform: "dola",
        view: "all",
        start_time: start,
        end_time: end,
      });
      errorTotal.value = resp.total;
      errorCountLoaded.value = true;
    } catch {
      // 角标拿不到就不显示，不打扰管理员。
    }
  };

  const applyFilters = () => {
    errorPage.value = 1;
    loadErrors();
  };

  const onErrorPageChange = (next: number) => {
    errorPage.value = next;
    loadErrors();
  };

  const onErrorPageSizeChange = (next: number) => {
    errorPageSize.value = next;
    errorPage.value = 1;
    loadErrors();
  };

  const openErrorDetail = (id: number) => {
    selectedErrorId.value = id;
    showErrorModal.value = true;
  };

  // 时间范围变化后角标要跟着变，否则会一直显示旧区间的数字。
  watch(rangeDays, () => {
    errorCountLoaded.value = false;
    void prefetchErrorCount();
  });

  return {
    errorRows,
    errorTotal,
    errorCountLoaded,
    errorLoading,
    errorPage,
    errorPageSize,
    pageSizeOptions,
    errorColumnKeys,
    errorFilters,
    selectedErrorId,
    showErrorModal,
    loadErrors,
    prefetchErrorCount,
    applyFilters,
    onErrorPageChange,
    onErrorPageSizeChange,
    openErrorDetail,
  };
}
