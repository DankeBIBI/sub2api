<template>
  <!--
    dola 视频任务详情弹窗。

    抽成独立组件而不是留在页面上：它有自己的展示规则（失败原因红框、
    漏计警告黄框）与字段映射，塞在 DolaConsoleView 里会让那个文件突破
    500 行的抽离阈值，而且这块 UI 完全可以脱离列表单独复用。

    v-if 不可省：BaseDialog 用 show 控制显隐，但插槽内容在父作用域求值，
    task 为 null 时插槽里的属性访问会抛；它同时也是 TS 收窄 task 的前提。
  -->
  <BaseDialog
    v-if="task"
    :show="task !== null"
    width="wide"
    :title="t('admin.dolaConsole.detail.title')"
    @close="emit('close')"
  >
    <div class="space-y-4">
      <div class="grid grid-cols-2 gap-3 text-sm">
        <div
          v-for="item in fields"
          :key="item.label"
          class="rounded-lg bg-gray-50 p-3 dark:bg-dark-800"
        >
          <div class="text-xs text-gray-500 dark:text-gray-400">
            {{ item.label }}
          </div>
          <div class="mt-0.5 break-all font-medium text-gray-900 dark:text-white">
            {{ item.value }}
          </div>
        </div>
      </div>

      <div
        v-if="task.last_error_message"
        class="rounded-lg border border-rose-200 bg-rose-50 p-3 text-sm dark:border-rose-900 dark:bg-rose-950/30"
        data-testid="dola-task-error"
      >
        <div class="font-medium text-rose-700 dark:text-rose-400">
          {{ t("admin.dolaConsole.detail.errorTitle") }}
        </div>
        <div class="mt-1 break-all text-rose-600 dark:text-rose-300">
          {{ task.last_error_message }}
        </div>
      </div>

      <div
        v-if="task.status === 'completed' && !task.billed"
        class="rounded-lg border border-amber-200 bg-amber-50 p-3 text-sm dark:border-amber-900 dark:bg-amber-950/30"
        data-testid="dola-task-unbilled-warning"
      >
        {{ t("admin.dolaConsole.detail.unbilledWarning") }}
      </div>
    </div>

    <template #footer>
      <button class="btn btn-secondary" @click="emit('close')">
        {{ t("common.close") }}
      </button>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed } from "vue";
import { useI18n } from "vue-i18n";
import BaseDialog from "@/components/common/BaseDialog.vue";
import { formatDateTime } from "@/views/admin/ops/utils/opsFormatters";
import type { DolaAdminTask } from "@/api/admin/dola";

/** 入参 */
interface Props {
  /** 要展示的任务；为 null 时整个弹窗不渲染 */
  task: DolaAdminTask | null;
  /** 状态本地化函数：与列表保持同一套「未知状态展示原始值」规则 */
  statusLabel: (status: string) => string;
}

const props = defineProps<Props>();

const emit = defineEmits<{ (e: "close"): void }>();

const { t } = useI18n();

/** 详情字段：顺序按「身份 → 规格 → 归属 → 账务 → 时间」排。 */
const fields = computed(() => {
  const task = props.task;
  if (!task) {
    return [];
  }

  return [
    { label: t("admin.dolaConsole.columns.taskId"), value: task.task_id },
    {
      label: t("admin.dolaConsole.columns.status"),
      value: props.statusLabel(task.status),
    },
    { label: t("admin.dolaConsole.columns.model"), value: task.model },
    {
      label: t("admin.dolaConsole.columns.spec"),
      value: `${task.duration_seconds}s / ${task.ratio || "-"} / ${task.size || "-"}`,
    },
    {
      label: t("admin.dolaConsole.columns.account"),
      value: `#${task.account_id}`,
    },
    {
      label: t("admin.dolaConsole.columns.user"),
      value: `#${task.user_id}`,
    },
    {
      label: t("admin.dolaConsole.detail.billingResolution"),
      value: task.billing_resolution || "-",
    },
    {
      label: t("admin.dolaConsole.detail.remainingQuota"),
      value: task.remaining_quota < 0 ? "-" : String(task.remaining_quota),
    },
    {
      label: t("admin.dolaConsole.columns.createdAt"),
      value: formatDateTime(task.created_at),
    },
  ];
});
</script>
