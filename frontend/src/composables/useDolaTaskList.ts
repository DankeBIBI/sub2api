/**
 * useDolaTaskList —— dola 视频任务列表的状态与加载。
 *
 * 抽离理由：任务列表这一坨（分页 + 过滤 + 时间区间 + 加载态 + 错误提示）
 * 有 100 多行，与错误列表的逻辑完全平行。两者都留在页面里会让
 * DolaConsoleView 突破 700 行，而它们本身是各自独立、可单测的单元。
 *
 * 与 useDolaErrorLogs 的区别：这里不涉及 ops 的 platform 锁定，
 * 也不做角标预取 —— 那是错误列表独有的关注点。
 */

import { computed, ref, type Ref } from "vue";
import { useI18n } from "vue-i18n";
import { listDolaTasks, type DolaAdminTask } from "@/api/admin/dola";
import {
  getConfiguredTableDefaultPageSize,
  getConfiguredTablePageSizeOptions,
} from "@/utils/tablePreferences";
import { useAppStore } from "@/stores";

/** dola 后端允许的每页条数上限，与 service.DolaVideoService 的常量保持一致。 */
export const DOLA_MAX_PAGE_SIZE = 100;

/**
 * 已知任务状态集合：用于区分「能本地化」与「需要展示原始值」。
 *
 * 与 service/dola_video.go 的四个状态常量一一对应。
 */
const KNOWN_STATUSES = ["queued", "in_progress", "completed", "failed"] as const;

/** 时间区间形态：与页面上的 timeRange computed 对齐。 */
export interface DolaTimeRange {
  start?: string;
  end?: string;
}

export function useDolaTaskList(timeRange: Ref<DolaTimeRange>) {
  const { t } = useI18n();
  const appStore = useAppStore();

  const tasks = ref<DolaAdminTask[]>([]);
  const total = ref(0);
  const page = ref(1);
  const pageSize = ref(getConfiguredTableDefaultPageSize());
  const query = ref("");
  const selectedTask = ref<DolaAdminTask | null>(null);
  const loading = ref(false);
  const activeFilterAccount = ref("");

  /** 任务列表过滤条件；空串表示「不限」。 */
  const filters = ref<{ status: string; billed: string }>({
    status: "",
    billed: "",
  });

  /**
   * 翻页器的每页条数选项。
   *
   * 必须覆盖全局配置：全局允许配到 1000，而 dola 后端把 page_size 硬截在 100。
   * 不覆盖的话，管理员选 200 时 Pagination 本地按 200 算总页数，
   * 服务端只回 100 条，翻到下一页就是空的 —— 表现成「数据随机少一半」。
   */
  const pageSizeOptions = computed(() =>
    getConfiguredTablePageSizeOptions().filter(
      (size) => size <= DOLA_MAX_PAGE_SIZE,
    ),
  );

  /**
   * 账号筛选 id。
   *
   * 必须先校验再传给后端：activeFilterAccount 来自 URL query，
   * 手工改成 "abc" 时 Number() 会得到 NaN，axios 序列化成 "NaN"，
   * 后端解析失败后按「不过滤」处理 —— 管理员看到全量数据却以为已筛选。
   */
  const accountScope = computed<number | undefined>(() => {
    const raw = activeFilterAccount.value.trim();
    if (!raw) {
      return undefined;
    }

    const parsed = Number(raw);
    if (!Number.isFinite(parsed) || parsed < 0) {
      return undefined;
    }

    return parsed;
  });

  const loadTasks = async () => {
    loading.value = true;
    try {
      const { start, end } = timeRange.value;
      const resp = await listDolaTasks({
        page: page.value,
        page_size: pageSize.value,
        status: filters.value.status || undefined,
        // 不传表示「不限」，传空串会被后端三态解析当成 false（=未计费），
        // 与预期完全相反，所以这里必须显式转 undefined。
        billed: filters.value.billed
          ? filters.value.billed === "true"
          : undefined,
        q: query.value.trim() || undefined,
        account_id: accountScope.value,
        start_time: start,
        end_time: end,
      });
      tasks.value = resp.items;
      total.value = resp.total;
    } catch (error) {
      console.error("Failed to load dola tasks:", error);
      appStore.showError(t("admin.dolaConsole.loadTasksFailed"));
    } finally {
      loading.value = false;
    }
  };

  /** 改过滤条件后回到第一页：否则可能停在一个已不存在的页码上。 */
  const applyFilters = () => {
    page.value = 1;
    loadTasks();
  };

  const onPageChange = (next: number) => {
    page.value = next;
    loadTasks();
  };

  const onPageSizeChange = (next: number) => {
    pageSize.value = next;
    page.value = 1;
    loadTasks();
  };

  /**
   * 任务状态文案。
   *
   * 未知状态**展示原始值**而不是回显 i18n key 路径：
   * 后端将来加第五种状态时，管理员应该看到 "cancelled" 这个真实值，
   * 而不是 `admin.dolaConsole.status.cancelled` 这种一看就是 bug 的字符串。
   */
  const statusLabel = (status: string): string => {
    if ((KNOWN_STATUSES as readonly string[]).includes(status)) {
      return t(`admin.dolaConsole.status.${status}`);
    }

    return status;
  };

  /**
   * 状态徽标样式。
   *
   * 颜色语义与 DolaVideoView 的用户端保持一致：failed 是唯一的红，
   * completed 是绿，queued/in_progress 用灰/蓝区分「在排队」还是「已开工」——
   * 这两者对管理员的意义不同（前者可能还没轮到，后者说明上游已经收下）。
   */
  const statusBadgeClass = (status: string): string => {
    switch (status) {
      case "completed":
        return "bg-emerald-100 text-emerald-700 dark:bg-emerald-900/40 dark:text-emerald-300";
      case "failed":
        return "bg-rose-100 text-rose-700 dark:bg-rose-900/40 dark:text-rose-300";
      case "in_progress":
        return "bg-blue-100 text-blue-700 dark:bg-blue-900/40 dark:text-blue-300";
      default:
        return "bg-gray-100 text-gray-700 dark:bg-dark-700 dark:text-gray-300";
    }
  };

  /** 本页失败数：只统计当前页，前端拿不到全量分组统计。 */
  const failedCount = computed(
    () => tasks.value.filter((task) => task.status === "failed").length,
  );

  /**
   * 本页「已出片但未计费」数。
   *
   * 这类是真实的资金敞口（用户已拿到视频但没扣钱），与失败是两回事：
   * 失败没损失，未计费是白送。
   */
  const unbilledCompletedCount = computed(
    () =>
      tasks.value.filter(
        (task) =>
          task.status === "completed" && !task.billed && !task.reversed,
      ).length,
  );

  return {
    tasks,
    total,
    page,
    pageSize,
    pageSizeOptions,
    query,
    filters,
    selectedTask,
    loading,
    activeFilterAccount,
    failedCount,
    unbilledCompletedCount,
    statusLabel,
    statusBadgeClass,
    loadTasks,
    applyFilters,
    onPageChange,
    onPageSizeChange,
  };
}
