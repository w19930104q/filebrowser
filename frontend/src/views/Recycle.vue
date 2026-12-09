<template>
  <div class="dashboard recycle-page">
    <header-bar show-menu show-logo />

    <Errors v-if="error" :error-code="error.status ?? 500" />

    <div v-else class="card recycle-card">
      <div class="card-title">
        <h2>{{ t("recycle.title") }}</h2>
        <div class="recycle-policy">
          <span class="recycle-policy-item">
            <i class="material-icons">schedule</i>
            {{ t("recycle.retention") }}:
            {{ t("recycle.days", { days: summary?.retentionDays ?? 30 }) }}
          </span>
          <span class="recycle-policy-item">
            <i class="material-icons">storage</i>
            {{ t("recycle.quota") }}:
            {{
              summary && summary.quotaBytes > 0
                ? prettyBytes(summary.quotaBytes, { binary: true })
                : t("recycle.quotaUnlimited")
            }}
          </span>
        </div>
      </div>

      <div class="card-content">
        <p class="small recycle-description">{{ t("recycle.description") }}</p>

        <div class="recycle-toolbar">
          <label v-if="isAdmin" class="recycle-filter">
            <span>{{ t("recycle.viewAs") }}</span>
            <select v-model="filter" class="input" @change="load">
              <option value="mine">{{ t("recycle.myBin") }}</option>
              <option value="all">{{ t("recycle.allUsers") }}</option>
              <option
                v-for="user in adminUsers"
                :key="user.id"
                :value="String(user.id)"
              >
                {{ user.username }}
              </option>
            </select>
          </label>

          <div class="recycle-toolbar-actions">
            <button
              class="button button--flat"
              type="button"
              :disabled="loading"
              :title="t('buttons.refresh')"
              @click="load"
            >
              <i class="material-icons">refresh</i>
            </button>
            <button
              class="button button--flat button--red"
              type="button"
              :disabled="loading || items.length === 0"
              @click="emptyBin"
            >
              <i class="material-icons">delete_forever</i>
              {{ emptyButtonLabel }}
            </button>
          </div>
        </div>

        <div v-if="loading" class="message">
          <div class="spinner">
            <div class="bounce1"></div>
            <div class="bounce2"></div>
            <div class="bounce3"></div>
          </div>
          <span>{{ t("recycle.loading") }}</span>
        </div>

        <template v-else>
          <table v-if="items.length > 0" class="recycle-table">
            <thead>
              <tr>
                <th>{{ t("recycle.name") }}</th>
                <th>{{ t("recycle.originalPath") }}</th>
                <th class="recycle-size-column">{{ t("recycle.size") }}</th>
                <th class="recycle-time-column">
                  {{ t("recycle.deletedAt") }}
                </th>
                <th class="recycle-time-column">
                  {{ t("recycle.expiresAt") }}
                </th>
                <th v-if="isAdmin" class="recycle-owner-column">
                  {{ t("recycle.owner") }}
                </th>
                <th></th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="item in items" :key="item.id">
                <td>
                  <span class="recycle-name">
                    <i class="material-icons">
                      {{ item.isDir ? "folder" : "insert_drive_file" }}
                    </i>
                    <span>{{ item.name }}</span>
                  </span>
                </td>
                <td class="recycle-path" :title="item.originalPath">
                  {{ item.originalPath }}
                </td>
                <td class="recycle-size-column">{{ formatSize(item.size) }}</td>
                <td class="recycle-time-column">
                  {{ formatDate(item.deletedAt) }}
                </td>
                <td class="recycle-time-column">
                  <span :title="formatDate(item.expiresAt)">
                    {{ fromNow(item.expiresAt) }}
                  </span>
                </td>
                <td v-if="isAdmin" class="recycle-owner-column">
                  {{ item.username || item.userID }}
                </td>
                <td class="recycle-actions">
                  <button
                    class="action recycle-action"
                    type="button"
                    :title="t('recycle.restore')"
                    :aria-label="t('recycle.restore')"
                    @click="restoreItem(item)"
                  >
                    <i class="material-icons">restore</i>
                  </button>
                  <button
                    class="action recycle-action recycle-danger"
                    type="button"
                    :title="t('recycle.purge')"
                    :aria-label="t('recycle.purge')"
                    @click="purgeItem(item)"
                  >
                    <i class="material-icons">delete_forever</i>
                  </button>
                </td>
              </tr>
            </tbody>
          </table>

          <h2 v-else class="message recycle-empty">
            <i class="material-icons">restore_from_trash</i>
            <span>{{ t("recycle.empty") }}</span>
          </h2>
        </template>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, inject, onMounted, ref } from "vue";
import { useI18n } from "vue-i18n";
import dayjs from "dayjs";
import prettyBytes from "pretty-bytes";

import { recycle as recycleApi, users as usersApi } from "@/api";
import type { RecycleItem, RecycleList } from "@/api/recycle";
import { StatusError } from "@/api/utils";
import { useAuthStore } from "@/stores/auth";
import Errors from "@/views/Errors.vue";

const { t } = useI18n();
const authStore = useAuthStore();
const $showError = inject<IToastError>("$showError")!;
const $showSuccess = inject<IToastSuccess>("$showSuccess")!;

const items = ref<RecycleItem[]>([]);
const summary = ref<RecycleList | null>(null);
const loading = ref(false);
const error = ref<StatusError | null>(null);
const adminUsers = ref<IUser[]>([]);
const filter = ref<string>("mine");

const isAdmin = computed(() => Boolean(authStore.user?.perm.admin));

const emptyButtonLabel = computed(() => {
  if (!isAdmin.value || filter.value === "mine") {
    return t("recycle.emptyMine");
  }
  if (filter.value === "all") {
    return t("recycle.emptyAll");
  }
  const user = adminUsers.value.find(
    (entry) => String(entry.id) === filter.value
  );
  return t("recycle.emptyUser", { user: user?.username ?? filter.value });
});

function formatSize(size: number): string {
  return prettyBytes(size, { binary: true });
}

function formatDate(value: string): string {
  return dayjs(value).format("YYYY-MM-DD HH:mm");
}

function fromNow(value: string): string {
  return dayjs(value).fromNow();
}

function currentQuery(): { all?: boolean; userID?: number } {
  if (!isAdmin.value || filter.value === "mine") {
    return {};
  }
  if (filter.value === "all") {
    return { all: true };
  }
  const userID = Number(filter.value);
  return Number.isFinite(userID) && userID > 0 ? { userID } : {};
}

async function load(): Promise<void> {
  loading.value = true;
  error.value = null;
  try {
    const data = await recycleApi.list(currentQuery());
    items.value = data.items;
    summary.value = data;
  } catch (err) {
    if (err instanceof StatusError) {
      error.value = err;
    } else {
      $showError(err instanceof Error ? err : String(err));
    }
  } finally {
    loading.value = false;
  }
}

async function restoreItem(item: RecycleItem): Promise<void> {
  try {
    await recycleApi.restore(item.id);
    $showSuccess(t("recycle.restoreSuccess"));
    await load();
  } catch (err) {
    if (err instanceof StatusError && err.status === 409) {
      $showError(t("recycle.restoreConflict"));
    } else if (err instanceof StatusError && err.status === 413) {
      $showError(t("recycle.quotaExceeded"));
    } else {
      $showError(err instanceof Error ? err : String(err));
    }
  }
}

async function purgeItem(item: RecycleItem): Promise<void> {
  if (!window.confirm(t("recycle.confirmPurge", { name: item.name }))) {
    return;
  }
  try {
    await recycleApi.purge(item.id);
    $showSuccess(t("recycle.purgeSuccess"));
    await load();
  } catch (err) {
    $showError(err instanceof Error ? err : String(err));
  }
}

async function emptyBin(): Promise<void> {
  const query = currentQuery();
  const message = query.all
    ? t("recycle.confirmEmptyAll")
    : query.userID
      ? t("recycle.confirmEmptyUser", {
          user:
            adminUsers.value.find((user) => user.id === query.userID)
              ?.username ?? String(query.userID),
        })
      : t("recycle.confirmEmptyMine");
  if (!window.confirm(message)) {
    return;
  }
  try {
    const result = await recycleApi.empty(query);
    $showSuccess(t("recycle.emptySuccess", { count: result.removed }));
    await load();
  } catch (err) {
    $showError(err instanceof Error ? err : String(err));
  }
}

onMounted(async () => {
  await load();
  if (isAdmin.value) {
    try {
      adminUsers.value = await usersApi.getAll();
    } catch (err) {
      // The recycle list still works; the user filter is an administrative
      // convenience and its absence must not block the page.
      console.error("failed to load users for recycle filter", err);
    }
  }
});
</script>

<style scoped>
.recycle-card {
  max-width: 1400px;
}

.recycle-page .card-title {
  align-items: center;
  flex-wrap: wrap;
  gap: 0.75rem;
}

.recycle-policy {
  display: flex;
  flex-wrap: wrap;
  gap: 1rem;
  color: var(--textSecondary);
  font-size: 0.85em;
}

.recycle-policy-item {
  display: inline-flex;
  align-items: center;
  gap: 0.35rem;
  white-space: nowrap;
}

.recycle-policy-item .material-icons {
  font-size: 1.1em;
}

.recycle-description {
  max-width: 60rem;
  margin-top: 0;
}

.recycle-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 1rem;
  flex-wrap: wrap;
  margin: 1rem 0;
}

.recycle-filter {
  display: inline-flex;
  align-items: center;
  gap: 0.5rem;
  font-size: 0.9em;
}

.recycle-filter select {
  min-width: 12rem;
  padding: 0.45rem 0.6rem;
}

.recycle-toolbar-actions {
  display: flex;
  align-items: center;
  gap: 0.25rem;
}

.recycle-toolbar-actions .material-icons {
  vertical-align: middle;
  margin-right: 0.25rem;
}

.recycle-table {
  font-size: 0.92em;
}

.recycle-name {
  display: inline-flex;
  align-items: center;
  gap: 0.45rem;
  max-width: 22rem;
}

.recycle-name span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.recycle-name .material-icons {
  color: var(--iconSecondary);
  flex: 0 0 auto;
}

.recycle-path {
  max-width: 24rem;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  direction: ltr;
  text-align: left;
}

.recycle-size-column {
  white-space: nowrap;
}

.recycle-time-column {
  white-space: nowrap;
}

.recycle-owner-column {
  white-space: nowrap;
}

.recycle-actions {
  white-space: nowrap;
  text-align: right;
}

.recycle-action {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding: 0.35rem;
  color: var(--blue);
}

.recycle-danger {
  color: var(--dark-red);
}

.recycle-empty {
  justify-content: center;
  padding: 3rem 1rem;
}

.recycle-empty .material-icons {
  font-size: 2.5rem;
  margin-right: 0.5rem;
}

@media (max-width: 900px) {
  .recycle-time-column,
  .recycle-owner-column {
    display: none;
  }

  .recycle-path {
    max-width: 12rem;
  }
}
</style>
