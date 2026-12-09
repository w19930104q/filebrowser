<template>
  <div class="card floating">
    <div class="card-content">
      <p>{{ t("prompts.forceLogoutUser") }}</p>
    </div>

    <div class="card-action">
      <button
        class="button button--flat button--grey"
        @click="layoutStore.closeHovers"
        :aria-label="t('buttons.cancel')"
        :title="t('buttons.cancel')"
        tabindex="1"
      >
        {{ t("buttons.cancel") }}
      </button>
      <button
        id="focus-prompt"
        class="button button--flat button--red"
        @click="layoutStore.currentPrompt?.confirm"
        :aria-label="t('settings.forceLogoutSessions')"
        :title="t('settings.forceLogoutSessions')"
        tabindex="2"
      >
        {{ t("settings.forceLogoutSessions") }}
      </button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useLayoutStore } from "@/stores/layout";
import { useI18n } from "vue-i18n";

const layoutStore = useLayoutStore();
const { t } = useI18n();
</script>
