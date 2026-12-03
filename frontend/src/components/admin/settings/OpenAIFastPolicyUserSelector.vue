<template>
  <div ref="rootRef" class="relative">
    <div
      class="flex min-h-[38px] flex-wrap items-center gap-1.5 rounded-lg border border-gray-300 bg-white px-2 py-1.5 focus-within:border-primary-500 focus-within:ring-1 focus-within:ring-primary-500 dark:border-dark-600 dark:bg-dark-800"
      @click="inputRef?.focus()"
    >
      <span
        v-for="userId in modelValue"
        :key="userId"
        class="inline-flex items-center gap-1 rounded bg-gray-100 px-2 py-0.5 text-xs text-gray-800 dark:bg-dark-700 dark:text-gray-200"
        :data-user-id="userId"
      >
        <span>{{ labelFor(userId) }}</span>
        <span
          v-if="statusFor(userId)"
          class="text-[11px] text-gray-500 dark:text-gray-400"
        >
          ({{ statusFor(userId) }})
        </span>
        <button
          type="button"
          class="text-gray-400 hover:text-gray-700 dark:hover:text-gray-200"
          :aria-label="t('admin.settings.openaiFastPolicy.userSelectorRemove')"
          @click.stop="removeUser(userId)"
        >
          &times;
        </button>
      </span>
      <input
        ref="inputRef"
        v-model="query"
        type="text"
        class="min-w-[120px] flex-1 border-0 bg-transparent p-0 text-sm text-gray-900 placeholder-gray-400 focus:ring-0 dark:text-white"
        :placeholder="t('admin.settings.openaiFastPolicy.userSelectorPlaceholder')"
        role="combobox"
        aria-autocomplete="list"
        :aria-expanded="dropdownOpen ? 'true' : 'false'"
        @focus="dropdownOpen = true"
        @keydown.escape="dropdownOpen = false"
      />
    </div>

    <div
      v-if="dropdownOpen && (query.trim() !== '' || searching || searchError)"
      class="absolute z-20 mt-1 max-h-60 w-full overflow-auto rounded-lg border border-gray-200 bg-white py-1 shadow-lg dark:border-dark-600 dark:bg-dark-800"
      role="listbox"
    >
      <div
        v-if="searching"
        class="px-3 py-2 text-sm text-gray-500 dark:text-gray-400"
      >
        {{ t("admin.settings.openaiFastPolicy.userSelectorSearching") }}
      </div>
      <div
        v-else-if="searchError"
        class="px-3 py-2 text-sm text-red-600 dark:text-red-400"
      >
        {{ t("admin.settings.openaiFastPolicy.userSelectorLoadFailed") }}
      </div>
      <div
        v-else-if="results.length === 0"
        class="px-3 py-2 text-sm text-gray-500 dark:text-gray-400"
      >
        {{ t("admin.settings.openaiFastPolicy.userSelectorNoResults") }}
      </div>
      <template v-else>
        <button
          v-for="user in results"
          :key="user.id"
          type="button"
          role="option"
          class="flex w-full items-center justify-between px-3 py-2 text-left text-sm hover:bg-gray-100 disabled:opacity-50 dark:hover:bg-dark-700"
          :disabled="selectedSet.has(user.id)"
          @mousedown.prevent
          @click="addUser(user)"
        >
          <span class="truncate text-gray-900 dark:text-white">{{ user.email }}</span>
          <span
            v-if="user.status === 'disabled'"
            class="ml-2 shrink-0 text-xs text-gray-500 dark:text-gray-400"
          >
            {{ t("admin.settings.openaiFastPolicy.userSelectorDisabledUser") }}
          </span>
        </button>
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useI18n } from "vue-i18n";
import { adminAPI } from "@/api/admin";
import type { AdminUser } from "@/types";

const SEARCH_DEBOUNCE_MS = 300;
const SEARCH_PAGE_SIZE = 10;

const props = defineProps<{
  modelValue: number[];
}>();

const emit = defineEmits<{
  (e: "update:modelValue", value: number[]): void;
}>();

const { t } = useI18n();

const rootRef = ref<HTMLElement | null>(null);
const inputRef = ref<HTMLInputElement | null>(null);
const query = ref("");
const dropdownOpen = ref(false);
const searching = ref(false);
const searchError = ref(false);
const results = ref<AdminUser[]>([]);

// Hydrated users keyed by ID. A missing entry means the lookup has not finished
// or failed; a null entry means the user was not found.
const knownUsers = ref<Record<number, AdminUser | null>>({});

const selectedSet = computed(() => new Set(props.modelValue));

let debounceTimer: ReturnType<typeof setTimeout> | null = null;
// Monotonic sequence guards against responses from older queries overwriting newer ones.
let searchSeq = 0;
let hydrateSeq = 0;

function labelFor(userId: number): string {
  const user = knownUsers.value[userId];
  if (user) return user.email;
  return t("admin.settings.openaiFastPolicy.userSelectorUnknownUser", { id: userId });
}

function statusFor(userId: number): string {
  // A null entry means the lookup failed, which the backend reports for deleted users.
  if (knownUsers.value[userId] === null) {
    return t("admin.settings.openaiFastPolicy.userSelectorDeletedUser");
  }
  const user = knownUsers.value[userId];
  if (!user) return "";
  if (user.status === "disabled") {
    return t("admin.settings.openaiFastPolicy.userSelectorDisabledUser");
  }
  return "";
}

async function runSearch(keyword: string) {
  const seq = ++searchSeq;
  searching.value = true;
  searchError.value = false;
  try {
    const page = await adminAPI.users.list(1, SEARCH_PAGE_SIZE, { search: keyword });
    if (seq !== searchSeq) return;
    results.value = page.items ?? [];
    for (const user of results.value) {
      knownUsers.value[user.id] = user;
    }
  } catch {
    if (seq !== searchSeq) return;
    results.value = [];
    searchError.value = true;
  } finally {
    if (seq === searchSeq) searching.value = false;
  }
}

watch(query, (value) => {
  if (debounceTimer) clearTimeout(debounceTimer);
  // Typing opens the results list, even if the input was not focused first.
  dropdownOpen.value = true;
  const keyword = value.trim();
  if (keyword === "") {
    // Invalidate any in-flight search so its response cannot land after the query is cleared.
    searchSeq++;
    results.value = [];
    searching.value = false;
    searchError.value = false;
    return;
  }
  debounceTimer = setTimeout(() => {
    debounceTimer = null;
    void runSearch(keyword);
  }, SEARCH_DEBOUNCE_MS);
});

// Hydrate existing IDs so the chips show emails. Unknown or deleted IDs keep the
// fallback label. This never rewrites modelValue.
async function hydrateExisting(ids: number[]) {
  const seq = ++hydrateSeq;
  const missing = ids.filter((id) => !(id in knownUsers.value));
  for (const id of missing) {
    try {
      const user = await adminAPI.users.getById(id);
      if (seq !== hydrateSeq) return;
      knownUsers.value[id] = user;
    } catch {
      if (seq !== hydrateSeq) return;
      knownUsers.value[id] = null;
    }
  }
}

watch(
  () => props.modelValue.slice(),
  (ids) => {
    void hydrateExisting(ids);
  },
  { immediate: true },
);

function addUser(user: AdminUser) {
  if (selectedSet.value.has(user.id)) return;
  knownUsers.value[user.id] = user;
  emit("update:modelValue", [...props.modelValue, user.id]);
  query.value = "";
}

function removeUser(userId: number) {
  emit(
    "update:modelValue",
    props.modelValue.filter((id) => id !== userId),
  );
}

function onDocumentClick(event: MouseEvent) {
  if (!rootRef.value) return;
  if (!rootRef.value.contains(event.target as Node)) {
    dropdownOpen.value = false;
  }
}

onMounted(() => {
  document.addEventListener("click", onDocumentClick);
});

onBeforeUnmount(() => {
  document.removeEventListener("click", onDocumentClick);
  if (debounceTimer) {
    clearTimeout(debounceTimer);
    debounceTimer = null;
  }
  // Invalidate in-flight responses so they cannot write to unmounted state.
  searchSeq++;
  hydrateSeq++;
});
</script>
