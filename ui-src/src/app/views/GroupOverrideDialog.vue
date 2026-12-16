<script setup lang="ts">
import { UiButton, UiDialog } from '../../components/ui'
import GroupOverrideSection from './GroupOverrideSection.vue'

// Отдельное окно «Привязка IP» (слово владельца 16.12.2026): секция IP
// Override НЕ живёт в настройках группы - открывается кнопкой в строке
// группы; внутри - прежняя GroupOverrideSection без изменений (она
// сама читает/пишет /mt/groups/{id}/override и показывает статус relay).
const props = defineProps<{ groupId: string; groupName?: string }>()
const open = defineModel<boolean>('open', { default: false })
</script>

<template>
  <UiDialog
    v-model:open="open"
    :title="props.groupName ? `Привязка IP — ${props.groupName}` : 'Привязка IP'"
    width="620px"
  >
    <GroupOverrideSection
      :group-id="props.groupId"
      :open="open"
    />
    <template #footer>
      <UiButton @click="open = false">
        Закрыть
      </UiButton>
    </template>
  </UiDialog>
</template>
