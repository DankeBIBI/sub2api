<template>
  <div class="card">
    <!-- 卡片头：标题 + 说明 + 操作 -->
    <div
      class="flex flex-wrap items-start justify-between gap-3 border-b border-gray-100 px-6 py-4 dark:border-dark-700"
    >
      <div class="min-w-0">
        <h2 class="text-lg font-semibold text-gray-900 dark:text-white">
          {{ t("admin.settings.modelTiers.title") }}
        </h2>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
          {{ t("admin.settings.modelTiers.description") }}
        </p>
        <p
          class="mt-1 rounded bg-amber-50 px-2 py-1 text-xs text-amber-700 dark:bg-amber-900/20 dark:text-amber-400"
        >
          {{ t("admin.settings.modelTiers.disclaimer") }}
        </p>
      </div>
      <div class="flex shrink-0 gap-2">
        <button
          type="button"
          class="btn btn-secondary btn-sm"
          :disabled="loading || saving"
          @click="handleAddModel"
        >
          {{ t("admin.settings.modelTiers.addModel") }}
        </button>
        <button
          type="button"
          class="btn btn-secondary btn-sm"
          :disabled="loading || saving || !hasOverrides"
          @click="handleReset"
        >
          {{ t("admin.settings.modelTiers.resetAll") }}
        </button>
        <button
          type="button"
          class="btn btn-primary btn-sm"
          :disabled="loading || saving || !dirty"
          @click="handleSave"
        >
          {{ saving ? t("common.saving") : t("common.save") }}
        </button>
      </div>
    </div>

    <!-- 卡片体 -->
    <div class="space-y-4 p-6">
      <div
        v-if="loading"
        class="flex items-center gap-2 text-gray-500 dark:text-gray-400"
      >
        <div
          class="h-4 w-4 animate-spin rounded-full border-b-2 border-primary-600"
        ></div>
        {{ t("common.loading") }}
      </div>

      <p
        v-else-if="modelNames.length === 0"
        class="text-sm text-gray-500 dark:text-gray-400"
      >
        {{ t("admin.settings.modelTiers.empty") }}
      </p>

      <template v-else>
        <!-- 每个模型一个可折叠区块 -->
        <div
          v-for="name in modelNames"
          :key="name"
          class="rounded-lg border border-gray-200 dark:border-dark-600"
        >
          <button
            type="button"
            class="flex w-full items-center justify-between gap-3 px-4 py-3 text-left"
            @click="toggleExpanded(name)"
          >
            <span class="min-w-0">
              <span class="block truncate font-medium text-gray-900 dark:text-white">
                {{ name }}
              </span>
              <span
                v-if="isOverridden(name)"
                class="mt-0.5 inline-block rounded bg-blue-50 px-1.5 py-0.5 text-xs text-blue-600 dark:bg-blue-900/30 dark:text-blue-300"
              >
                {{ t("admin.settings.modelTiers.customized") }}
              </span>
            </span>
            <span class="flex shrink-0 items-center gap-2">
              <button
                type="button"
                class="btn btn-secondary btn-sm"
                :title="t('admin.settings.modelTiers.resetOne')"
                @click.stop="resetOne(name)"
              >
                {{ t("admin.settings.modelTiers.resetOne") }}
              </button>
              <button
                type="button"
                class="btn btn-secondary btn-sm text-red-600 dark:text-red-400"
                :title="t('admin.settings.modelTiers.removeModel')"
                @click.stop="removeModel(name)"
              >
                {{ t("common.delete") }}
              </button>
              <Icon
                :name="expanded.includes(name) ? 'chevronUp' : 'chevronDown'"
                size="sm"
                class="text-gray-400"
              />
            </span>
          </button>

          <!-- 展开区：档位编辑 -->
          <div
            v-if="expanded.includes(name)"
            class="space-y-4 border-t border-gray-100 px-4 py-4 dark:border-dark-700"
          >
            <!-- 画幅 -->
            <div>
              <label class="mb-2 block text-sm font-medium text-gray-900 dark:text-white">
                {{ t("admin.settings.modelTiers.ratios") }}
              </label>
              <div class="flex flex-wrap gap-2">
                <button
                  v-for="option in RATIO_OPTIONS"
                  :key="option"
                  type="button"
                  class="rounded px-2.5 py-1 text-xs transition"
                  :class="
                    currentTiers(name).ratios.includes(option)
                      ? 'bg-primary-600 text-white'
                      : 'bg-gray-100 text-gray-600 hover:bg-gray-200 dark:bg-dark-600 dark:text-gray-300'
                  "
                  @click="toggleInList(name, 'ratios', option)"
                >
                  {{ option }}
                </button>
              </div>
            </div>

            <!-- 时长 -->
            <div>
              <label class="mb-2 block text-sm font-medium text-gray-900 dark:text-white">
                {{ t("admin.settings.modelTiers.durations") }}
              </label>
              <div class="flex flex-wrap gap-2">
                <button
                  v-for="option in DURATION_OPTIONS"
                  :key="option"
                  type="button"
                  class="rounded px-2.5 py-1 text-xs transition"
                  :class="
                    currentTiers(name).durations.includes(option)
                      ? 'bg-primary-600 text-white'
                      : 'bg-gray-100 text-gray-600 hover:bg-gray-200 dark:bg-dark-600 dark:text-gray-300'
                  "
                  @click="toggleInList(name, 'durations', option)"
                >
                  {{ option }}s
                </button>
              </div>
            </div>

            <!-- 分辨率 -->
            <div>
              <label class="mb-2 block text-sm font-medium text-gray-900 dark:text-white">
                {{ t("admin.settings.modelTiers.resolutions") }}
              </label>
              <div class="flex flex-wrap gap-2">
                <button
                  v-for="option in RESOLUTION_OPTIONS"
                  :key="option"
                  type="button"
                  class="rounded px-2.5 py-1 text-xs transition"
                  :class="
                    currentTiers(name).resolutions.includes(option)
                      ? 'bg-primary-600 text-white'
                      : 'bg-gray-100 text-gray-600 hover:bg-gray-200 dark:bg-dark-600 dark:text-gray-300'
                  "
                  @click="toggleInList(name, 'resolutions', option)"
                >
                  {{ option }}
                </button>
              </div>
            </div>

            <!-- 参考图 -->
            <div class="flex flex-wrap items-end gap-4">
              <div>
                <label class="mb-2 block text-sm font-medium text-gray-900 dark:text-white">
                  {{ t("admin.settings.modelTiers.referenceMode") }}
                </label>
                <div class="flex gap-2">
                  <button
                    v-for="option in REFERENCE_MODE_OPTIONS"
                    :key="option.value"
                    type="button"
                    class="rounded px-2.5 py-1 text-xs transition"
                    :class="
                      currentTiers(name).reference_mode === option.value
                        ? 'bg-primary-600 text-white'
                        : 'bg-gray-100 text-gray-600 hover:bg-gray-200 dark:bg-dark-600 dark:text-gray-300'
                    "
                    @click="setReferenceMode(name, option.value)"
                  >
                    {{ t(option.labelKey) }}
                  </button>
                </div>
              </div>
              <div v-if="currentTiers(name).reference_mode === 'image'">
                <label class="mb-2 block text-sm font-medium text-gray-900 dark:text-white">
                  {{ t("admin.settings.modelTiers.maxReferenceImages") }}
                </label>
                <input
                  type="number"
                  min="0"
                  max="10"
                  class="input input-sm w-24"
                  :value="currentTiers(name).max_reference_images"
                  @input="setMaxReferenceImages(name, $event)"
                />
              </div>
            </div>
          </div>
        </div>
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { useI18n } from "vue-i18n";
import {
  getModelTiers,
  updateModelTiers,
  type ModelTiers,
  type ModelTiersCatalog,
} from "@/api/admin/settings";
import { useAppStore } from "@/stores/app";
import { extractApiErrorMessage } from "@/utils/apiError";
import Icon from "@/components/icons/Icon.vue";

/** 可选画幅（覆盖 dola 06 文档实测的三种） */
const RATIO_OPTIONS = ["16:9", "9:16", "1:1"];
/** 可选时长档位（秒） */
const DURATION_OPTIONS = [5, 10, 15, 30];
/** 可选分辨率标签（仅展示用） */
const RESOLUTION_OPTIONS = ["480p", "720p", "1080p"];
/** 参考图模式选项（label 走 i18n） */
const REFERENCE_MODE_OPTIONS = [
  { value: "none" as const, labelKey: "admin.settings.modelTiers.referenceModeNone" },
  { value: "image" as const, labelKey: "admin.settings.modelTiers.referenceModeImage" },
];

const { t } = useI18n();
const appStore = useAppStore();

const loading = ref(false);
const saving = ref(false);
const expanded = ref<string[]>([]);
/** 服务端返回的生效目录 */
const catalog = ref<ModelTiersCatalog>({});
/** 内置默认值，用于「恢复默认」和「已自定义」标记 */
const builtins = ref<ModelTiersCatalog>({});
/** 本地编辑副本，保存成功后才回写 catalog */
const draft = ref<ModelTiersCatalog>({});

const modelNames = computed(() => Object.keys(draft.value).sort());

/** 有任何一项与内置默认值不同即为「已自定义」 */
const hasOverrides = computed(() =>
  Object.keys(draft.value).some((name) => !sameTiers(draft.value[name], builtins.value[name])),
);

/** 草稿与生效目录不一致才允许保存 */
const dirty = computed(() => !sameCatalog(draft.value, catalog.value));

/** 当前某模型的档位（不存在时给一份可用的空壳） */
function currentTiers(name: string): ModelTiers {
  return (
    draft.value[name] ?? {
      ratios: [],
      resolutions: [],
      durations: [],
      reference_mode: "none",
      max_reference_images: 0,
    }
  );
}

function isOverridden(name: string): boolean {
  return !sameTiers(draft.value[name], builtins.value[name]);
}

function cloneCatalog(source: ModelTiersCatalog): ModelTiersCatalog {
  const out: ModelTiersCatalog = {};
  for (const [name, tiers] of Object.entries(source)) {
    out[name] = {
      ratios: [...tiers.ratios],
      resolutions: [...tiers.resolutions],
      durations: [...tiers.durations],
      reference_mode: tiers.reference_mode,
      max_reference_images: tiers.max_reference_images,
    };
  }

  return out;
}

function sameTiers(a?: ModelTiers, b?: ModelTiers): boolean {
  if (!a || !b) {
    return a === b;
  }
  // 数组顺序不该影响相等性：后端会按字典序归一后再存。
  const norm = (list: (string | number)[]) => [...list].map(String).sort().join(",");

  return (
    norm(a.ratios) === norm(b.ratios) &&
    norm(a.resolutions) === norm(b.resolutions) &&
    norm(a.durations) === norm(b.durations) &&
    a.reference_mode === b.reference_mode &&
    a.max_reference_images === b.max_reference_images
  );
}

function sameCatalog(a: ModelTiersCatalog, b: ModelTiersCatalog): boolean {
  const names = new Set([...Object.keys(a), ...Object.keys(b)]);
  for (const name of names) {
    if (!sameTiers(a[name], b[name])) {
      return false;
    }
  }

  return true;
}

function toggleExpanded(name: string) {
  expanded.value = expanded.value.includes(name)
    ? expanded.value.filter((item) => item !== name)
    : [...expanded.value, name];
}

/** 在列表型字段里增删一项 */
function toggleInList(name: string, field: "ratios" | "durations" | "resolutions", value: string | number) {
  const tiers = { ...currentTiers(name) };
  const list = [...tiers[field]] as (string | number)[];
  const index = list.indexOf(value);

  if (index >= 0) {
    list.splice(index, 1);
  } else {
    list.push(value);
  }

  // 时长/画幅全清会让客户端没有任何可选项，兜底保留第一项。
  if (list.length === 0) {
    list.push(field === "durations" ? DURATION_OPTIONS[0] : RATIO_OPTIONS[0]);
  }

  tiers[field] = list as never;
  draft.value = { ...draft.value, [name]: tiers };
}

function setReferenceMode(name: string, mode: ModelTiers["reference_mode"]) {
  const tiers = { ...currentTiers(name), reference_mode: mode };
  // 不支持参考图却留着数量上限是自相矛盾的配置，一并清掉。
  if (mode === "none") {
    tiers.max_reference_images = 0;
  }
  draft.value = { ...draft.value, [name]: tiers };
}

function setMaxReferenceImages(name: string, event: Event) {
  const raw = (event.target as HTMLInputElement).value;
  const parsed = Number.parseInt(raw, 10);
  const tiers = {
    ...currentTiers(name),
    max_reference_images: Number.isNaN(parsed) ? 0 : Math.max(0, Math.min(10, parsed)),
  };
  draft.value = { ...draft.value, [name]: tiers };
}

/** 新增模型：默认给一份与 2.0 相同的档位，避免管理员从零填 */
function handleAddModel() {
  const name = window.prompt(t("admin.settings.modelTiers.addModelPrompt"));
  const key = name?.trim();
  if (!key) {
    return;
  }
  if (draft.value[key]) {
    appStore.showError(t("admin.settings.modelTiers.modelExists"));

    return;
  }

  const fallback = builtins.value["dola-seedance-2.0"] ?? {
    ratios: [...RATIO_OPTIONS],
    resolutions: ["720p"],
    durations: [...DURATION_OPTIONS],
    reference_mode: "image" as const,
    max_reference_images: 1,
  };
  draft.value = { ...draft.value, [key]: cloneCatalog({ seed: fallback }).seed };
  expanded.value = [...expanded.value, key];
}

/** 单个模型恢复默认 */
function resetOne(name: string) {
  const base = builtins.value[name];
  if (!base) {
    // 内置里没有这个模型，只能整体删掉。
    const next = { ...draft.value };
    delete next[name];
    draft.value = next;

    return;
  }

  draft.value = { ...draft.value, [name]: cloneCatalog({ seed: base }).seed };
}

/** 全部恢复默认 = 清空自定义目录 */
function handleReset() {
  draft.value = cloneCatalog(builtins.value);
  appStore.showSuccess(t("admin.settings.modelTiers.resetDone"));
}

function removeModel(name: string) {
  if (!window.confirm(t("admin.settings.modelTiers.removeConfirm", { name }))) {
    return;
  }
  const next = { ...draft.value };
  delete next[name];
  draft.value = next;
  expanded.value = expanded.value.filter((item) => item !== name);
}

async function handleSave() {
  saving.value = true;
  try {
    const response = await updateModelTiers(draft.value);
    catalog.value = cloneCatalog(response.catalog);
    builtins.value = cloneCatalog(response.builtins);
    draft.value = cloneCatalog(response.catalog);
    appStore.showSuccess(t("admin.settings.modelTiers.saveSuccess"));
  } catch (error) {
    appStore.showError(
      extractApiErrorMessage(error, t("admin.settings.modelTiers.saveFailed")),
    );
  } finally {
    saving.value = false;
  }
}

async function load() {
  loading.value = true;
  try {
    const response = await getModelTiers();
    catalog.value = cloneCatalog(response.catalog);
    builtins.value = cloneCatalog(response.builtins);
    draft.value = cloneCatalog(response.catalog);
  } catch (error) {
    appStore.showError(
      extractApiErrorMessage(error, t("admin.settings.modelTiers.loadFailed")),
    );
  } finally {
    loading.value = false;
  }
}

onMounted(load);

defineExpose({
  /** 供父组件在切换 tab 时按需刷新 */
  reload: load,
});
</script>
