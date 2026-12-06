<template>
  <AppLayout>
    <div class="space-y-6">
      <!-- 页头：标题 + 统计概览 -->
      <div class="card p-5">
        <div class="flex flex-wrap items-center justify-between gap-4">
          <div>
            <h1 class="text-xl font-bold text-gray-900 dark:text-white">
              {{ t("admin.dolaConsole.title") }}
            </h1>
            <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
              {{ t("admin.dolaConsole.description") }}
            </p>
          </div>
          <div class="flex gap-3">
            <div
              v-for="card in summaryCards"
              :key="card.key"
              class="min-w-[104px] rounded-lg border border-gray-200 px-3 py-2 dark:border-dark-700 dark:bg-dark-800"
            >
              <div class="text-xs text-gray-500 dark:text-gray-400">
                {{ card.label }}
              </div>
              <div
                class="mt-0.5 text-lg font-semibold"
                :class="card.valueClass"
              >
                {{ card.value }}
              </div>
            </div>
          </div>
        </div>
      </div>

      <!-- 账号额度概览：账号粒度，用户侧刻意不暴露这一层 -->
      <div class="card p-5">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <h2 class="text-sm font-semibold text-gray-900 dark:text-white">
            {{ t("admin.dolaConsole.overview.title") }}
          </h2>
          <button
            class="btn btn-ghost text-xs"
            data-testid="dola-overview-refresh"
            @click="loadOverview"
          >
            <Icon name="refresh" size="xs" />
            {{ t("common.refresh") }}
          </button>
        </div>

        <!-- 加载中不渲染任何数字：空卡比假数字安全 -->
        <div v-if="overview" class="mt-4 space-y-3">
          <div class="flex flex-wrap gap-3">
            <div
              v-for="card in overviewCards"
              :key="card.key"
              class="min-w-[104px] rounded-lg border border-gray-200 px-3 py-2 dark:border-dark-700 dark:bg-dark-800"
            >
              <div class="text-xs text-gray-500 dark:text-gray-400">
                {{ card.label }}
              </div>
              <div class="mt-0.5 text-lg font-semibold" :class="card.valueClass">
                {{ card.value }}
              </div>
            </div>
          </div>

          <!-- 全池不可用：这是最需要立刻报警的信号，必须显眼 -->
          <div
            v-if="overview.ready_accounts === 0"
            class="rounded-lg border border-rose-200 bg-rose-50 p-3 text-sm text-rose-700 dark:border-rose-900 dark:bg-rose-950/30 dark:text-rose-300"
            data-testid="dola-no-ready-accounts"
          >
            {{ t("admin.dolaConsole.overview.noReadyAccounts") }}
            <span
              v-if="overview.not_ready_account_ids.length > 0"
              class="ml-1 text-xs"
            >{{ t("admin.dolaConsole.overview.notReadyIds", { ids: overview.not_ready_account_ids.join(", ") }) }}</span>
          </div>

          <!--
            统计缺口：数字能显示但不可信。必须显式提示，
            否则管理员会把「统计失败→按 0 计」读成「额度很充裕」。
          -->
          <div
            v-else-if="overview.stats_failed_accounts > 0"
            class="rounded-lg border border-amber-200 bg-amber-50 p-3 text-sm text-amber-700 dark:border-amber-900 dark:bg-amber-950/30 dark:text-amber-300"
            data-testid="dola-partial-stats"
          >
            {{ t("admin.dolaConsole.overview.partialStats", { count: overview.stats_failed_accounts }) }}
          </div>

          <div v-if="overview.ready_accounts > 0" class="overflow-hidden rounded-lg border border-gray-200 dark:border-dark-700">
            <table class="w-full text-sm">
              <thead class="bg-gray-50 text-xs text-gray-500 dark:bg-dark-800 dark:text-gray-400">
                <tr>
                  <th class="px-3 py-2 text-left font-medium">
                    {{ t("admin.dolaConsole.overview.account") }}
                  </th>
                  <th class="px-3 py-2 text-left font-medium">
                    {{ t("admin.dolaConsole.overview.used") }}
                  </th>
                  <th class="px-3 py-2 text-left font-medium">
                    {{ t("admin.dolaConsole.overview.remaining") }}
                  </th>
                  <th class="px-3 py-2 text-left font-medium">
                    {{ t("admin.dolaConsole.overview.models") }}
                  </th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="acc in overview.accounts"
                  :key="acc.account_id"
                  class="border-t border-gray-100 dark:border-dark-700"
                >
                  <td class="px-3 py-2">
                    <button
                      class="text-primary-600 underline decoration-dashed underline-offset-2 hover:text-primary-700 dark:text-primary-400"
                      @click="scopeToAccount(acc.account_id)"
                    >
                      {{ acc.account_name || `#${acc.account_id}` }}
                    </button>
                  </td>
                  <td
                    class="px-3 py-2"
                    :class="
                      acc.stats_failed
                        ? 'text-gray-400 dark:text-gray-500'
                        : 'text-gray-700 dark:text-gray-300'
                    "
                    :title="acc.stats_failed ? t('admin.dolaConsole.overview.statsFailedHint') : undefined"
                  >
                    {{ acc.stats_failed ? "-" : `${acc.used} / ${acc.limit}` }}
                  </td>
                  <td
                    class="px-3 py-2"
                    :class="
                      acc.exhausted
                        ? 'font-medium text-rose-600 dark:text-rose-400'
                        : acc.stats_failed
                          ? 'text-gray-400 dark:text-gray-500'
                          : 'text-gray-700 dark:text-gray-300'
                    "
                  >
                    {{ acc.stats_failed ? "-" : acc.remaining }}
                    <span v-if="acc.exhausted" class="ml-1 text-xs">
                      ({{ t("admin.dolaConsole.billing.exhausted") }})
                    </span>
                  </td>
                  <td class="px-3 py-2 text-xs text-gray-500 dark:text-gray-400">
                    {{ formatModelBreakdown(acc.by_model) }}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>

      <!-- 子页签：任务 / 错误 -->
      <div class="card overflow-hidden rounded-2xl">
        <div class="flex border-b border-gray-200 dark:border-dark-700">
          <button
            v-for="tab in tabs"
            :key="tab.key"
            class="flex items-center gap-2 border-b-2 px-5 py-3 text-sm font-medium transition-colors"
            :class="
              activeTab === tab.key
                ? 'border-primary-500 text-primary-600 dark:text-primary-400'
                : 'border-transparent text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200'
            "
            :data-testid="`dola-tab-${tab.key}`"
            @click="switchTab(tab.key)"
          >
            <Icon :name="tab.icon" size="sm" />
            {{ tab.label }}
            <span
              v-if="tab.badge && tab.badge > 0"
              class="rounded-full bg-rose-100 px-1.5 py-0.5 text-[10px] font-semibold text-rose-700 dark:bg-rose-900/40 dark:text-rose-300"
            >{{ tab.badge }}</span>
          </button>
        </div>

        <!-- 过滤器 -->
        <div class="space-y-3 border-b border-gray-100 p-4 dark:border-dark-700/50">
          <div class="flex flex-wrap items-end gap-3">
            <div class="min-w-[240px] flex-1">
              <label class="input-label">{{
                t("admin.dolaConsole.filters.search")
              }}</label>
              <Input
                v-model="query"
                :placeholder="t('admin.dolaConsole.filters.searchPlaceholder')"
                data-testid="dola-search"
                @enter="applyFilters"
              />
            </div>

            <div v-if="activeTab === 'tasks'" class="w-40">
              <label class="input-label">{{
                t("admin.dolaConsole.filters.status")
              }}</label>
              <Select
                v-model="filters.status"
                :options="statusOptions"
                @change="applyFilters"
              />
            </div>

            <div v-if="activeTab === 'tasks'" class="w-36">
              <label class="input-label">{{
                t("admin.dolaConsole.filters.billed")
              }}</label>
              <Select
                v-model="filters.billed"
                :options="billedOptions"
                @change="applyFilters"
              />
            </div>

            <div v-if="activeTab === 'errors'" class="w-40">
              <label class="input-label">{{
                t("admin.dolaConsole.filters.phase")
              }}</label>
              <Select
                v-model="errorFilters.phase"
                :options="phaseOptions"
                @change="applyFilters"
              />
            </div>

            <div class="w-40">
              <label class="input-label">{{
                t("admin.dolaConsole.filters.range")
              }}</label>
              <Select
                v-model="rangeDays"
                :options="rangeOptions"
                @change="applyFilters"
              />
            </div>

            <button class="btn btn-primary" data-testid="dola-refresh" @click="refresh">
              <Icon name="refresh" size="sm" />
              {{ t("common.refresh") }}
            </button>
          </div>

          <!-- 账号快捷筛选：从统计卡点进来时展示，允许一键撤销 -->
          <div
            v-if="activeFilterAccount"
            class="flex items-center gap-2 text-sm"
            data-testid="dola-account-filter-hint"
          >
            <span class="text-gray-500 dark:text-gray-400">
              {{ t("admin.dolaConsole.filters.accountScope") }}
            </span>
            <span class="font-medium text-gray-900 dark:text-white">
              {{ activeFilterAccount }}
            </span>
            <button
              class="text-primary-600 underline underline-offset-2 hover:text-primary-700 dark:text-primary-400"
              @click="clearAccountScope"
            >
              {{ t("common.clear") }}
            </button>
          </div>
        </div>

        <!-- 任务列表 -->
        <div v-if="activeTab === 'tasks'" class="min-h-0">
          <DataTable
            :columns="taskColumns"
            :data="tasks"
            :loading="loading"
            clickable-rows
            @rowClick="openTaskDetail"
          >
            <template #cell-task_id="{ row }">
              <button
                class="max-w-[220px] truncate font-mono text-xs text-primary-600 hover:underline dark:text-primary-400"
                :title="row.task_id"
              >
                {{ row.task_id }}
              </button>
            </template>

            <template #cell-status="{ row }">
              <span
                class="inline-flex items-center rounded px-2 py-0.5 text-xs font-medium"
                :class="statusBadgeClass(row.status)"
              >
                {{ statusLabel(row.status) }}
              </span>
            </template>

            <template #cell-model="{ row }">
              <div class="space-y-0.5">
                <div class="text-sm font-medium text-gray-900 dark:text-white">
                  {{ row.model || "-" }}
                </div>
                <div
                  v-if="row.upstream_model"
                  class="text-xs text-gray-500 dark:text-gray-400"
                >
                  ↳ {{ row.upstream_model }}
                </div>
              </div>
            </template>

            <template #cell-spec="{ row }">
              <span class="text-sm text-gray-600 dark:text-gray-400">
                {{ row.duration_seconds }}s ·
                {{ row.ratio || row.size || "-" }}
              </span>
            </template>

            <template #cell-prompt_preview="{ row }">
              <span
                class="block max-w-[280px] truncate text-sm text-gray-600 dark:text-gray-400"
                :title="row.prompt_preview"
              >
                {{ row.prompt_preview || "-" }}
              </span>
            </template>

            <template #cell-billing="{ row }">
              <div class="flex flex-wrap items-center gap-1">
                <span
                  v-if="row.billed"
                  class="inline-flex items-center rounded px-1.5 py-0.5 text-[10px] font-medium bg-emerald-100 text-emerald-700 dark:bg-emerald-900/40 dark:text-emerald-300"
                >
                  {{ t("admin.dolaConsole.billing.billed") }}
                </span>
                <span
                  v-else-if="row.status === 'completed'"
                  class="inline-flex items-center rounded px-1.5 py-0.5 text-[10px] font-medium bg-amber-100 text-amber-700 dark:bg-amber-900/40 dark:text-amber-300"
                >
                  {{ t("admin.dolaConsole.billing.unbilled") }}
                </span>
                <span
                  v-else
                  class="text-xs text-gray-400 dark:text-gray-500"
                >-</span>
                <span
                  v-if="row.reversed"
                  class="inline-flex items-center rounded px-1.5 py-0.5 text-[10px] font-medium bg-slate-200 text-slate-700 dark:bg-slate-700 dark:text-slate-200"
                >
                  {{ t("admin.dolaConsole.billing.reversed") }}
                </span>
              </div>
            </template>

            <template #cell-account_id="{ row }">
              <button
                class="text-sm text-primary-600 underline decoration-dashed underline-offset-2 hover:text-primary-700 dark:text-primary-400"
                :title="t('admin.dolaConsole.filters.scopeToAccount')"
                data-testid="dola-scope-account"
                @click.stop="scopeToAccount(row.account_id)"
              >
                #{{ row.account_id }}
              </button>
            </template>

            <template #cell-user_id="{ row }">
              <span class="text-sm text-gray-600 dark:text-gray-400">
                #{{ row.user_id }}
              </span>
            </template>

            <template #cell-created_at="{ row }">
              <span
                class="text-sm text-gray-600 dark:text-gray-400"
                :title="row.task_id"
              >
                {{ formatDateTime(row.created_at) }}
              </span>
            </template>

            <template #cell-last_error_message="{ row }">
              <span
                v-if="row.last_error_message"
                class="block max-w-[320px] truncate text-sm text-rose-600 dark:text-rose-400"
                :title="row.last_error_message"
              >
                {{ row.last_error_message }}
              </span>
              <span v-else class="text-sm text-gray-400 dark:text-gray-500">-</span>
            </template>
          </DataTable>

          <div v-if="total > 0" class="flex justify-end border-t border-gray-100 p-3 dark:border-dark-700">
            <Pagination
              :total="total"
              :page="page"
              :page-size="pageSize"
              :page-size-options="pageSizeOptions"
              @update:page="onPageChange"
              @update:pageSize="onPageSizeChange"
            />
          </div>
        </div>

        <!-- 错误列表：直接复用 ops 的 OpsErrorLogTable（platform 固定 dola） -->
        <div v-else class="min-h-0">
          <OpsErrorLogTable
            flat
            :rows="errorRows"
            :total="errorTotal"
            :loading="errorLoading"
            :page="errorPage"
            :page-size="errorTablePageSize"
            :visible-column-keys="errorColumnKeys"
            @openErrorDetail="openErrorDetail"
            @update:page="onErrorPageChange"
            @update:pageSize="onErrorPageSizeChange"
          />
        </div>
      </div>
    </div>

    <!-- 任务详情弹窗 -->
    <DolaTaskDetailModal
      :task="selectedTask"
      :status-label="statusLabel"
      @close="selectedTask = null"
    />

    <!-- 错误详情：复用 ops 的详情弹窗，保证两处口径一致 -->
    <OpsErrorDetailModal
      v-model:show="showErrorModal"
      :error-id="selectedErrorId"
      error-type="request"
    />
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { useI18n } from "vue-i18n";
import AppLayout from "@/components/layout/AppLayout.vue";
import DataTable from "@/components/common/DataTable.vue";
import Pagination from "@/components/common/Pagination.vue";
import Icon from "@/components/icons/Icon.vue";
import Input from "@/components/common/Input.vue";
import Select from "@/components/common/Select.vue";
import OpsErrorLogTable from "@/views/admin/ops/components/OpsErrorLogTable.vue";
import OpsErrorDetailModal from "@/views/admin/ops/components/OpsErrorDetailModal.vue";
import DolaTaskDetailModal from "@/views/admin/components/DolaTaskDetailModal.vue";
import { formatDateTime } from "@/views/admin/ops/utils/opsFormatters";
import type { DolaAdminTask } from "@/api/admin/dola";
import { getDolaCapacityOverview, type DolaAdminCapacityOverview } from "@/api/admin/dola";
import type { Column } from "@/components/common/types";
import { useDolaTaskList } from "@/composables/useDolaTaskList";
import { useDolaErrorLogs } from "@/composables/useDolaErrorLogs";

/** 子页签 */
type DolaConsoleTab = "tasks" | "errors";

const { t } = useI18n();
const route = useRoute();
const router = useRouter();

const activeTab = ref<DolaConsoleTab>("tasks");
const rangeDays = ref("7");

// -- Start -- 时间范围 --

/**
 * 计算时间区间的起止（ISO8601）。
 *
 * days=0 表示不限，返回 undefined —— 不传时间参数而不是传一个极早的时间戳，
 * 后端据此跳过时间过滤，避免给 Postgres 塞一个可能导致索引失效的常量。
 */
const timeRange = computed<{ start?: string; end?: string }>(() => {
  const days = Number(rangeDays.value);
  if (!days || days <= 0) {
    return {};
  }

  const end = new Date();
  const start = new Date(end.getTime() - days * 24 * 60 * 60 * 1000);

  return { start: start.toISOString(), end: end.toISOString() };
});

// -- End --

// -- Start -- 额度概览 --

/**
 * 账号级额度概览。
 *
 * 与任务列表的筛选条件**不联动**：额度是「今天的池子还剩多少」，
 * 与时间范围/状态过滤无关，套上筛选反而会让人误以为看到的是筛选后的额度。
 */
const overview = ref<DolaAdminCapacityOverview | null>(null);

const loadOverview = async () => {
  try {
    overview.value = await getDolaCapacityOverview();
  } catch (error) {
    // 静默失败：概览是辅助信息，不该让整页报错。
    // 任务列表才是这个页面的主数据源。
    console.error("Failed to load dola capacity overview:", error);
    overview.value = null;
  }
};

const overviewCards = computed(() => {
  const o = overview.value;
  if (!o) {
    return [];
  }

  return [
    {
      key: "ready",
      label: t("admin.dolaConsole.overview.readyAccounts"),
      value: `${o.ready_accounts} / ${o.total_accounts}`,
      // 「一个能用的都没有」是最需要立刻发现的故障，必须标红。
      valueClass:
        o.ready_accounts === 0
          ? "text-rose-600 dark:text-rose-400"
          : "text-gray-900 dark:text-white",
    },
    {
      key: "remaining",
      label: t("admin.dolaConsole.overview.remainingPoints"),
      value: `${o.remaining_points} / ${o.total_points}`,
      valueClass:
        o.remaining_points === 0
          ? "text-amber-600 dark:text-amber-400"
          : "text-gray-900 dark:text-white",
    },
    {
      key: "day",
      label: t("admin.dolaConsole.overview.day"),
      value: o.day,
      valueClass: "text-sm text-gray-500 dark:text-gray-400",
    },
  ];
});

/**
 * 逐模型用量文案。
 *
 * 展示**上游模型键**（seedance_v2.5）而不是对外名（dola-seedance-2.5）：
 * 管理员排障时要对上上游会话与日志，对外名反而多一次映射、容易对错。
 * 没有用量时显示「-」而不是空串：空单元格在表格里读起来像「加载中」。
 */
const formatModelBreakdown = (byModel: Record<string, number>): string => {
  const entries = Object.entries(byModel ?? {}).filter(([, count]) => count > 0);
  if (entries.length === 0) {
    return "-";
  }

  return entries.map(([model, count]) => `${model}×${count}`).join(", ");
};

// -- End --

// -- Start -- 数据源（两个 composable 并行、互不依赖） --

const {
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
  onPageChange,
  onPageSizeChange,
} = useDolaTaskList(timeRange);

const {
  errorRows,
  errorTotal,
  errorCountLoaded,
  errorLoading,
  errorPage,
  errorPageSize: errorTablePageSize,
  errorColumnKeys,
  errorFilters,
  selectedErrorId,
  showErrorModal,
  loadErrors,
  prefetchErrorCount,
  onErrorPageChange,
  onErrorPageSizeChange,
  openErrorDetail,
} = useDolaErrorLogs(timeRange, rangeDays);

// -- End --

// -- Start -- 选项与列定义 --

const statusOptions = computed(() => [
  { value: "", label: t("admin.dolaConsole.filters.all") },
  { value: "queued", label: t("admin.dolaConsole.status.queued") },
  { value: "in_progress", label: t("admin.dolaConsole.status.in_progress") },
  { value: "completed", label: t("admin.dolaConsole.status.completed") },
  { value: "failed", label: t("admin.dolaConsole.status.failed") },
]);

const billedOptions = computed(() => [
  { value: "", label: t("admin.dolaConsole.filters.all") },
  { value: "true", label: t("admin.dolaConsole.billing.billed") },
  { value: "false", label: t("admin.dolaConsole.billing.unbilled") },
]);

const phaseOptions = computed(() => [
  { value: "", label: t("admin.dolaConsole.filters.all") },
  { value: "request", label: t("admin.dolaConsole.phase.request") },
  { value: "auth", label: t("admin.dolaConsole.phase.auth") },
  { value: "account_auth", label: t("admin.dolaConsole.phase.account_auth") },
  { value: "routing", label: t("admin.dolaConsole.phase.routing") },
  { value: "upstream", label: t("admin.dolaConsole.phase.upstream") },
  { value: "network", label: t("admin.dolaConsole.phase.network") },
  { value: "internal", label: t("admin.dolaConsole.phase.internal") },
]);

const rangeOptions = computed(() => [
  { value: "1", label: t("admin.dolaConsole.range.today") },
  { value: "7", label: t("admin.dolaConsole.range.d7") },
  { value: "30", label: t("admin.dolaConsole.range.d30") },
  { value: "90", label: t("admin.dolaConsole.range.d90") },
  { value: "0", label: t("admin.dolaConsole.range.all") },
]);

const taskColumns = computed<Column[]>(() => [
  { key: "task_id", label: t("admin.dolaConsole.columns.taskId") },
  { key: "status", label: t("admin.dolaConsole.columns.status") },
  { key: "model", label: t("admin.dolaConsole.columns.model") },
  { key: "spec", label: t("admin.dolaConsole.columns.spec") },
  { key: "prompt_preview", label: t("admin.dolaConsole.columns.prompt") },
  { key: "billing", label: t("admin.dolaConsole.columns.billing") },
  { key: "account_id", label: t("admin.dolaConsole.columns.account") },
  { key: "user_id", label: t("admin.dolaConsole.columns.user") },
  { key: "created_at", label: t("admin.dolaConsole.columns.createdAt") },
  { key: "last_error_message", label: t("admin.dolaConsole.columns.error") },
]);

// -- End --

// -- Start -- 派生数据 --

const summaryCards = computed(() => [
  {
    key: "matched",
    // 标签必须写「符合条件」而不是「任务总数」：total 是**当前筛选条件**下的总数，
    // 管理员筛了「已失败」时它等于失败数，叫「任务总数」会读成站点全量。
    label: t("admin.dolaConsole.summary.matchedTasks"),
    value: total.value,
    valueClass: "text-gray-900 dark:text-white",
  },
  {
    key: "failed",
    label: t("admin.dolaConsole.summary.failed"),
    value: failedCount.value,
    valueClass:
      failedCount.value > 0
        ? "text-rose-600 dark:text-rose-400"
        : "text-gray-900 dark:text-white",
  },
  {
    key: "unbilled",
    label: t("admin.dolaConsole.summary.unbilled"),
    value: unbilledCompletedCount.value,
    valueClass:
      unbilledCompletedCount.value > 0
        ? "text-amber-600 dark:text-amber-400"
        : "text-gray-900 dark:text-white",
  },
]);

const tabs = computed(() => [
  {
    key: "tasks" as const,
    label: t("admin.dolaConsole.tabs.tasks"),
    icon: "play" as const,
    badge: 0,
  },
  {
    key: "errors" as const,
    label: t("admin.dolaConsole.tabs.errors"),
    icon: "exclamationTriangle" as const,
    // 未拉取过时返回 0（不渲染角标）：直接拿未初始化的 errorTotal 当角标，
    // 管理员会把「没显示」读成「没有错误」，而实际可能有几百条。
    badge: errorCountLoaded.value ? errorTotal.value : 0,
  },
]);

// -- End --

// -- Start -- 交互 --

/** 刷新当前页签的数据。 */
const refresh = () => {
  if (activeTab.value === "tasks") {
    loadTasks();
    return;
  }

  loadErrors();
};

/** 过滤器变更：两个页签都要重置到第一页，否则可能停在已不存在的页码上。 */
const applyFilters = () => {
  page.value = 1;
  errorPage.value = 1;
  refresh();
};

const switchTab = (tab: DolaConsoleTab) => {
  if (activeTab.value === tab) {
    return;
  }

  activeTab.value = tab;
  applyFilters();
};

const openTaskDetail = (row: DolaAdminTask) => {
  selectedTask.value = row;
};

const clearAccountScope = () => {
  activeFilterAccount.value = "";
  void router.replace({
    query: { ...route.query, account_id: undefined },
  });
  applyFilters();
};

/**
 * 按某个账号定向筛选。
 *
 * 入口刻意做成「点表格里的账号号」而不是另一个输入框：
 * 管理员看到一行失败任务时，最自然的下一步就是「这个号还失败了哪些」，
 * 让他去输入框敲 id 是把一个可推导动作变成了手工活。
 */
const scopeToAccount = (accountId: number) => {
  if (!Number.isFinite(accountId) || accountId <= 0) {
    return;
  }

  activeFilterAccount.value = String(accountId);
  void router.replace({
    query: { ...route.query, account_id: String(accountId) },
  });
  applyFilters();
};

// -- End --

// -- Start -- 生命周期与路由联动 --

watch(
  () => route.query.tab,
  (tab) => {
    if (tab === "errors" || tab === "tasks") {
      activeTab.value = tab;
    }
  },
  { immediate: true },
);

// 支持从别处带 account_id 跳进来做定向排查。
watch(
  () => route.query.account_id,
  (value) => {
    if (typeof value === "string" && value) {
      activeFilterAccount.value = value;
    }
  },
  { immediate: true },
);

onMounted(() => {
  refresh();
  void loadOverview();
  // 角标不依赖当前页签：即使停在「视频任务」，也应让管理员一眼看到
  // 那边堆了多少错误，否则这个角标要等他点过去才有意义。
  void prefetchErrorCount();
});

/**
 * 账号定向筛选后，概览不变（它本来就不受任务筛选影响），
 * 但任务列表要跟着过滤——这里显式重载一次让筛选立即可见。
 */

/** 页签切换时同步 URL，让刷新后停在同一个页签。 */
watch(activeTab, (tab) => {
  if (route.query.tab !== tab) {
    void router.replace({ query: { ...route.query, tab } });
  }
});

// -- End --
</script>
