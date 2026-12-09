<template>
  <errors v-if="error" :errorCode="error.status" />
  <div class="row" v-else-if="!layoutStore.loading">
    <div class="column">
      <div class="card">
        <div class="card-title">
          <h2>{{ t("settings.users") }}</h2>
          <router-link to="/settings/users/new"
            ><button class="button">
              {{ t("buttons.new") }}
            </button></router-link
          >
        </div>

        <div class="card-content full">
          <table>
            <tr>
              <th>{{ t("settings.username") }}</th>
              <th>{{ t("settings.admin") }}</th>
              <th>{{ t("settings.scope") }}</th>
              <th></th>
            </tr>

            <tr v-for="user in users" :key="user.id">
              <td>{{ user.username }}</td>
              <td>
                <i v-if="user.perm.admin" class="material-icons">done</i
                ><i v-else class="material-icons">close</i>
              </td>
              <td>{{ user.scope }}</td>
              <td class="small">
                <div class="user-actions">
                  <button
                    type="button"
                    class="button button--flat button--red user-action-button"
                    :title="t('settings.forceLogoutSessions')"
                    :aria-label="
                      t('settings.forceLogoutSessionsFor', {
                        username: user.username,
                      })
                    "
                    @click="confirmForceLogout(user)"
                  >
                    <i class="material-icons">logout</i>
                  </button>
                  <router-link
                    :to="'/settings/users/' + user.id"
                    :title="t('buttons.edit')"
                    :aria-label="t('buttons.edit')"
                    ><i class="material-icons">mode_edit</i></router-link
                  >
                </div>
              </td>
            </tr>
          </table>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { inject, onMounted, ref } from "vue";
import { useLayoutStore } from "@/stores/layout";
import { useAuthStore } from "@/stores/auth";
import { users as api } from "@/api";
import Errors from "@/views/Errors.vue";
import { useI18n } from "vue-i18n";
import { StatusError } from "@/api/utils";
import { logout } from "@/utils/auth";

const error = ref<StatusError | null>(null);
const users = ref<IUser[]>([]);

const layoutStore = useLayoutStore();
const authStore = useAuthStore();
const { t } = useI18n();
const $showError = inject<IToastError>("$showError")!;
const $showSuccess = inject<IToastSuccess>("$showSuccess")!;

onMounted(async () => {
  layoutStore.loading = true;

  try {
    users.value = await api.getAll();
  } catch (err) {
    if (err instanceof Error) {
      error.value = err;
    }
  } finally {
    layoutStore.loading = false;
  }
});

const confirmForceLogout = (user: IUser) => {
  layoutStore.showHover({
    prompt: "forceLogoutUser",
    confirm: () => {
      layoutStore.closeHovers();
      void forceLogout(user);
    },
  });
};

const forceLogout = async (user: IUser) => {
  try {
    await api.revokeSessions(user.id);

    // An administrator can revoke their own account from this list as well.
    // The revocation immediately invalidates the current token on the next
    // request; navigate to login now so the browser does not keep a stale UI.
    if (user.id === authStore.user?.id) {
      logout();
      return;
    }

    $showSuccess(t("settings.sessionsRevoked"));
  } catch (err) {
    if (err instanceof StatusError) {
      $showError(err.status === 403 ? t("errors.forbidden") : err);
    } else if (err instanceof Error) {
      $showError(err);
    }
  }
};
</script>

<style scoped>
.user-actions {
  display: flex;
  align-items: center;
  gap: 0.25rem;
}

.user-action-button {
  padding: 0;
  line-height: 0;
}

.user-actions a {
  display: inline-flex;
  align-items: center;
}
</style>
