<template>
  <errors v-if="error" :errorCode="error.status" />
  <div class="row" v-else-if="!layoutStore.loading">
    <div class="column">
      <div class="card">
        <div class="card-title">
          <h2>{{ t("settings.auditLog") }}</h2>
        </div>

        <div class="card-content">
          <form @submit.prevent="applyFilters">
            <div class="row">
              <div class="column" v-if="authStore.user?.perm.admin">
                <label class="small">{{ t("settings.auditActor") }}</label>
                <input
                  class="input input--block"
                  type="text"
                  v-model.trim="filters.actor"
                />
              </div>
              <div class="column">
                <label class="small">{{ t("settings.auditAction") }}</label>
                <select class="input input--block" v-model="filters.action">
                  <option value="">{{ t("settings.auditAllActions") }}</option>
                  <option v-for="a in actions" :key="a" :value="a">
                    {{ t(`settings.auditActions.${a}`) }}
                  </option>
                </select>
              </div>
              <div class="column">
                <label class="small">{{ t("settings.auditPathPrefix") }}</label>
                <input
                  class="input input--block"
                  type="text"
                  v-model.trim="filters.path"
                  placeholder="/docs"
                />
              </div>
            </div>
            <div class="row">
              <div class="column">
                <label class="small">{{ t("settings.auditFrom") }}</label>
                <input
                  class="input input--block"
                  type="datetime-local"
                  v-model="filters.from"
                />
              </div>
              <div class="column">
                <label class="small">{{ t("settings.auditTo") }}</label>
                <input
                  class="input input--block"
                  type="datetime-local"
                  v-model="filters.to"
                />
              </div>
              <div class="column">
                <label class="small">&nbsp;</label>
                <input
                  class="button button--block"
                  type="submit"
                  :value="t('settings.auditFilter')"
                />
              </div>
            </div>
          </form>
        </div>

        <div
          class="card-content full"
          v-if="result && result.events.length > 0"
        >
          <table>
            <tr>
              <th>{{ t("settings.auditTime") }}</th>
              <th>{{ t("settings.auditActor") }}</th>
              <th>{{ t("settings.auditAction") }}</th>
              <th>{{ t("settings.path") }}</th>
              <th>{{ t("settings.auditIP") }}</th>
            </tr>
            <tr v-for="event in result.events" :key="event.id">
              <td>{{ formatTime(event.time) }}</td>
              <td>{{ event.actor }}</td>
              <td>{{ t(`settings.auditActions.${event.action}`) }}</td>
              <td>{{ event.path }}</td>
              <td>{{ event.ip }}</td>
            </tr>
          </table>

          <div class="card-action">
            <button
              class="button"
              :disabled="page <= 1"
              @click="goToPage(page - 1)"
            >
              ‹
            </button>
            <span>
              {{
                t("settings.auditPageInfo", {
                  page: page,
                  pages: totalPages,
                  total: result.total,
                })
              }}
            </span>
            <button
              class="button"
              :disabled="page >= totalPages"
              @click="goToPage(page + 1)"
            >
              ›
            </button>
          </div>
        </div>
        <h2 class="message" v-else>
          <i class="material-icons">sentiment_dissatisfied</i>
          <span>{{ t("files.lonely") }}</span>
        </h2>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useAuthStore } from "@/stores/auth";
import { useLayoutStore } from "@/stores/layout";
import { audit as api } from "@/api";
import dayjs from "dayjs";
import Errors from "@/views/Errors.vue";
import { computed, reactive, ref, onMounted } from "vue";
import { useI18n } from "vue-i18n";
import { StatusError } from "@/api/utils";

const { t } = useI18n();

const layoutStore = useLayoutStore();
const authStore = useAuthStore();

const actions: AuditAction[] = [
  "login",
  "login_failed",
  "file_create",
  "file_update",
  "file_delete",
  "file_move",
  "file_copy",
  "upload",
  "download",
  "share_create",
  "share_delete",
  "user_create",
  "user_update",
  "user_delete",
];

const pageSize = 50;

const error = ref<StatusError | null>(null);
const result = ref<AuditResult | null>(null);
const page = ref(1);

const filters = reactive({
  actor: "",
  action: "",
  path: "",
  from: "",
  to: "",
});

const totalPages = computed(() => {
  if (!result.value || result.value.total === 0) return 1;
  return Math.ceil(result.value.total / pageSize);
});

const load = async () => {
  layoutStore.loading = true;
  try {
    result.value = await api.getLogs({
      actor: filters.actor,
      action: filters.action,
      path: filters.path,
      from: filters.from ? new Date(filters.from).toISOString() : "",
      to: filters.to ? new Date(filters.to).toISOString() : "",
      page: page.value,
      pageSize,
    });
  } catch (err) {
    if (err instanceof Error) {
      error.value = err;
    }
  } finally {
    layoutStore.loading = false;
  }
};

const applyFilters = () => {
  page.value = 1;
  load();
};

const goToPage = (p: number) => {
  page.value = p;
  load();
};

const formatTime = (time: string) => {
  return dayjs(time).format("YYYY-MM-DD HH:mm:ss");
};

onMounted(load);
</script>
