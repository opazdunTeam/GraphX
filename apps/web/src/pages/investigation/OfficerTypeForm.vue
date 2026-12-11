<script setup lang="ts">
import { computed, onScopeDispose, ref, useId } from 'vue'

import {
  ApiError,
  confirmOfficerType,
  type InvestigationSourceRecordPage,
} from '@/shared/api'

type OfficerType = NonNullable<
  InvestigationSourceRecordPage['items'][number]['confirmed_officer_type']
>

const props = defineProps<{ investigationId: string; recordId: string }>()
const emit = defineEmits<{ confirmed: [] }>()
const officerType = ref<OfficerType | ''>('')
const reason = ref('')
const reasonHintId = useId()
const busy = ref(false)
const error = ref('')
const validReason = computed(
  () =>
    /[^\p{White_Space}]/u.test(reason.value) &&
    !reason.value.includes('\0') &&
    [...reason.value].length <= 1000,
)
const lifetime = new AbortController()
onScopeDispose(() => lifetime.abort())

async function submit() {
  if (!officerType.value || !validReason.value || busy.value) return
  busy.value = true
  error.value = ''
  try {
    await confirmOfficerType(
      props.investigationId,
      props.recordId,
      officerType.value,
      reason.value,
      AbortSignal.any([lifetime.signal, AbortSignal.timeout(15_000)]),
    )
    if (!lifetime.signal.aborted) emit('confirmed')
  } catch (cause) {
    if (lifetime.signal.aborted) return
    error.value =
      cause instanceof ApiError && cause.status === 409
        ? 'Тип уже подтверждён или расследование закрыто. Обновите список записей.'
        : 'Не удалось сохранить подтверждение типа. Повторите попытку.'
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <form class="officer-type-form" @submit.prevent="submit">
    <label>
      Тип записи
      <select v-model="officerType" required :disabled="busy">
        <option value="" disabled>Выберите тип записи</option>
        <option value="person">Персона</option>
        <option value="organization">Организация</option>
      </select>
    </label>
    <label>
      Чем подтверждён тип?
      <textarea
        v-model="reason"
        :aria-describedby="reasonHintId"
        required
        maxlength="2000"
        :disabled="busy"
        rows="2"
      />
      <small :id="reasonHintId">
        Кратко укажите, какие сведения подтверждают тип этой записи и где вы их
        нашли. Ссылку можно добавить сюда же. До 1000 символов.
      </small>
    </label>
    <button
      class="secondary-action"
      type="submit"
      :disabled="busy || !officerType || !validReason"
    >
      Подтвердить тип
    </button>
    <p v-if="error" role="alert">{{ error }}</p>
  </form>
</template>

<style scoped>
.officer-type-form {
  display: grid;
  justify-items: start;
  gap: 0.6rem;
  margin-top: 1rem;
  max-width: 42rem;
}
.officer-type-form small {
  color: var(--muted);
  font-size: 0.8125rem;
  font-weight: 400;
}
</style>
