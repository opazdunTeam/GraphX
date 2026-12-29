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

const props = defineProps<{
  investigationId: string
  recordId: string
  claimId?: string
}>()
const emit = defineEmits<{
  confirmed: [focus: { submitter: HTMLElement | null; origin: Element | null }]
  defer: []
}>()
const officerType = ref<OfficerType | ''>('')
const basisType = ref<'record' | 'url' | ''>('')
const basisUrl = ref('')
const reason = ref('')
const groupId = useId()
const busy = ref(false)
const error = ref('')
const validURL =
  /^https:\/\/([A-Za-z0-9-]+\.)+[A-Za-z][A-Za-z0-9-]*\.?(:([0-9]{1,4}|[0-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?([/?#]([A-Za-z0-9._~!$&'()*+,;=:@/?#-]|%[0-9A-Fa-f]{2})*)?$/u
const basis = computed(() => {
  if (basisType.value === 'record' && props.claimId)
    return { basis_claim_id: props.claimId }
  const url = basisUrl.value.trim()
  if (
    basisType.value === 'url' &&
    validURL.test(url) &&
    URL.canParse(url) &&
    url.indexOf('#') === url.lastIndexOf('#') &&
    [...url].length <= 2000
  )
    return { basis_url: url }
  return undefined
})
const lifetime = new AbortController()
onScopeDispose(() => lifetime.abort())

async function submit(event: SubmitEvent) {
  if (!officerType.value || busy.value) return
  error.value = ''
  if (!basis.value) {
    error.value =
      basisType.value === 'url'
        ? 'Проверьте адрес. Нужна полная HTTPS-ссылка с доменным именем.'
        : 'Выберите материал, на котором основано решение.'
    return
  }
  const comment = reason.value.replace(
    /^\p{White_Space}+|\p{White_Space}+$/gu,
    '',
  )
  if ([...comment].length > 1000 || comment.includes('\0')) {
    error.value = 'Комментарий должен содержать не более 1000 символов.'
    return
  }
  const focus = {
    submitter: event.submitter ?? null,
    origin: document.activeElement,
  }
  busy.value = true
  try {
    await confirmOfficerType(
      props.investigationId,
      props.recordId,
      officerType.value,
      { ...basis.value, ...(comment ? { reason: comment } : {}) },
      AbortSignal.any([lifetime.signal, AbortSignal.timeout(15_000)]),
    )
    if (!lifetime.signal.aborted) emit('confirmed', focus)
  } catch (cause) {
    if (lifetime.signal.aborted) return
    error.value =
      cause instanceof ApiError && cause.status === 409
        ? 'Тип уже подтверждён или расследование закрыто. Обновите список записей.'
        : cause instanceof ApiError && cause.status === 400
          ? 'Проверьте выбранное основание или ссылку и повторите попытку.'
          : 'Не удалось сохранить тип записи. Повторите попытку.'
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <form class="officer-type-form" @submit.prevent="submit" @input="error = ''">
    <p>
      В ICIJ одна и та же метка Officer используется для людей и организаций.
      Для подтверждения найденной записи уточните её тип.
    </p>
    <fieldset class="choice" :disabled="busy">
      <legend>Кого описывает запись?</legend>
      <label>
        <input
          v-model="officerType"
          :name="`${groupId}-type`"
          type="radio"
          value="person"
        />
        <span>Человек</span>
      </label>
      <label>
        <input
          v-model="officerType"
          :name="`${groupId}-type`"
          type="radio"
          value="organization"
        />
        <span>Организация</span>
      </label>
    </fieldset>
    <p v-if="officerType === 'person'">
      После сохранения GraphX проверит совпадения с существующими карточками.
    </p>
    <p v-else-if="officerType === 'organization'">
      Эта запись не будет сопоставляться с человеком в текущем расследовании.
    </p>
    <fieldset class="choice" :disabled="busy">
      <legend>Основание решения</legend>
      <label v-if="claimId">
        <input
          v-model="basisType"
          :name="`${groupId}-basis`"
          type="radio"
          value="record"
        />
        <span>Запись ICIJ</span>
      </label>
      <label>
        <input
          v-model="basisType"
          :name="`${groupId}-basis`"
          type="radio"
          value="url"
        />
        <span>Другой источник</span>
      </label>
    </fieldset>
    <small v-if="basisType === 'record'">
      Используйте запись ICIJ, если её содержание подтверждает выбранный тип.
    </small>
    <label v-if="basisType === 'url'" class="officer-field">
      Ссылка на материал
      <input
        v-model="basisUrl"
        type="url"
        maxlength="2000"
        placeholder="https://"
        :disabled="busy"
      />
    </label>
    <details>
      <summary>Добавить комментарий</summary>
      <label class="officer-field">
        Кратко опишите основание решения
        <textarea v-model="reason" maxlength="1000" :disabled="busy" rows="2" />
      </label>
    </details>
    <p v-if="error" role="alert">{{ error }}</p>
    <div class="form-actions-row officer-actions">
      <button
        class="primary-action"
        type="submit"
        :disabled="busy || !officerType || !basisType"
      >
        {{ busy ? 'Сохраняем…' : 'Подтвердить тип' }}
      </button>
      <button
        class="secondary-action"
        type="button"
        :disabled="busy"
        @click="emit('defer')"
      >
        Решить позже
      </button>
    </div>
  </form>
</template>

<style scoped>
.officer-type-form {
  display: grid;
  justify-items: start;
  gap: 0.6rem;
  padding: 1rem;
  border: 1px solid var(--line);
  border-radius: var(--radius-sm);
  max-width: 42rem;
}
.officer-field {
  display: grid;
  gap: 0.35rem;
  width: min(100%, 34rem);
}
.officer-actions {
  width: min(100%, 22rem);
}
.officer-actions button {
  flex: 1 1 10rem;
  min-height: 48px;
}
.officer-type-form summary {
  cursor: pointer;
  color: var(--blue-dark);
}
.officer-type-form small {
  color: var(--muted);
  font-size: 0.8125rem;
  font-weight: 400;
}
</style>
