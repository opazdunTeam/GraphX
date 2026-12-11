<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'

import { isUuid, type MatchReview } from '@/shared/api'
import { ErrorState, EvidenceView, LoadingState } from '@/shared/ui'

import { useReviewDetail } from './useReviews'

const route = useRoute()
const router = useRouter()
const id = computed(() => String(route.params.reviewId))
const {
  review,
  loading,
  submitting,
  needsReload,
  investigationClosed,
  selection,
  loadError,
  submitError,
  load,
  submit,
} = useReviewDetail(id)
const selectedName = computed(
  () =>
    review.value?.candidates.find(
      ({ id }) => id === review.value?.decision?.candidate_id,
    )?.entity.display_name,
)
const versionCanBeSubmitted = computed(() =>
  Number.isSafeInteger(review.value?.lock_version),
)
const canDecide = computed(
  () =>
    review.value?.status === 'open' &&
    versionCanBeSubmitted.value &&
    !investigationClosed.value,
)
const decisionDisabled = computed(
  () => !canDecide.value || submitting.value || needsReload.value,
)
const statusLinkLabel = computed(() =>
  canDecide.value && !submitting.value && !submitError.value
    ? 'К статусу без решения'
    : 'К статусу расследования',
)

const strengthLabels = { strong: 'Сильный', medium: 'Средний', weak: 'Слабый' }
const outcomeLabels = {
  match: 'совпадение',
  mismatch: 'расхождение',
  unknown: 'неизвестно',
}

function canSelectType(type: string) {
  const record = review.value?.source_record
  return type === (record?.confirmed_officer_type ?? record?.record_type)
}

type ReviewAttribute = MatchReview['source_record']['attributes'][number]

function attributeLabel({ predicate, identifier_type }: ReviewAttribute) {
  if (identifier_type) return `Идентификатор (${identifier_type})`
  if (predicate === 'name') return 'Имя'
  if (predicate === 'jurisdiction') return 'Юрисдикция'
  if (predicate === 'date_of_birth') return 'Дата рождения'
  if (predicate === 'registration_date') return 'Дата регистрации'
  return predicate
}

function attributeValue(attribute: ReviewAttribute) {
  if (attribute.display_value != null) return attribute.display_value
  const value = [
    attribute.raw_value,
    attribute.normalized_value,
    attribute.value,
  ].find(hasAttributeValue)
  if (value == null) return 'Нет данных'
  return typeof value === 'string' ? value : JSON.stringify(value)
}

function hasAttributeValue(value: unknown) {
  if (value == null) return false
  if (typeof value === 'string') return /[^\p{White_Space}\p{Cc}]/u.test(value)
  if (typeof value === 'object') return Object.keys(value).length > 0
  return true
}

function showExplanation({
  explanation,
  code,
  label,
}: MatchReview['candidates'][number]['features'][number]) {
  return explanation !== code && explanation !== label
}

function isNormalized({ raw_value, normalized_value }: ReviewAttribute) {
  return !hasAttributeValue(raw_value) && hasAttributeValue(normalized_value)
}

async function save() {
  const result = await submit()
  if (result) {
    await router.push({
      name: 'investigation-status',
      params: { id: result.review.investigation_id },
      state: { resolvedEntityId: result.resolved_entity_id },
    })
  }
}
</script>

<template>
  <section class="investigation-page" aria-labelledby="page-title">
    <header class="page-heading status-heading">
      <h1 id="page-title">Проверка совпадения</h1>
      <RouterLink
        v-if="review"
        class="secondary-action"
        :to="{
          name: 'investigation-reviews',
          params: { id: review.investigation_id },
        }"
      >
        К списку проверок
      </RouterLink>
    </header>
    <LoadingState v-if="loading && !review" label="Загружаем проверку…" />
    <ErrorState
      v-if="loadError"
      :description="loadError.description"
      :request-id="loadError.requestId"
      retryable
      @retry="load"
    />
    <ErrorState
      v-if="submitError"
      title="Решение требует проверки"
      :description="submitError.description"
      :request-id="submitError.requestId"
    />
    <template v-if="review">
      <section class="panel" aria-labelledby="record-title">
        <h2 id="record-title">Исходная запись</h2>
        <dl class="status-details">
          <div>
            <dt>Имя записи</dt>
            <dd>{{ review.source_record.display_name ?? 'Нет данных' }}</dd>
          </div>
          <div>
            <dt>Источник</dt>
            <dd class="technical-value">
              {{ review.source_record.source_code }} ·
              {{ review.source_record.record_type }}
            </dd>
          </div>
          <div>
            <dt>Идентификатор записи в источнике</dt>
            <dd class="technical-value">
              {{ review.source_record.external_id ?? 'Нет данных' }}
            </dd>
          </div>
          <div v-if="review.source_record.confirmed_officer_type">
            <dt>Тип подтверждён вручную · персона</dt>
            <dd class="attribute-value">
              {{ review.source_record.officer_type_reason }}
            </dd>
          </div>
        </dl>
        <dl
          v-if="review.source_record.attributes.length"
          class="status-details review-attributes"
        >
          <div
            v-for="attribute in review.source_record.attributes"
            :key="attribute.claim_id"
          >
            <dt>{{ attributeLabel(attribute) }}</dt>
            <dd>
              <span class="attribute-value">
                {{ attributeValue(attribute) }}
              </span>
              <span v-if="isNormalized(attribute)">
                Нормализованное значение
              </span>
              <span v-if="attribute.jurisdiction">
                Юрисдикция: {{ attribute.jurisdiction }}
              </span>
              <EvidenceView
                :claim-id="attribute.claim_id"
                :evidence-url="attribute.evidence_url"
              />
            </dd>
          </div>
        </dl>
      </section>

      <form class="review-form" @submit.prevent="save">
        <fieldset :disabled="decisionDisabled">
          <legend>Кандидаты</legend>
          <p v-if="review.candidates.length">
            Относительный балл помогает сравнивать кандидатов и не является
            вероятностью совпадения.
          </p>
          <p v-else>Кандидатов нет.</p>
          <div
            v-for="candidate in review.candidates"
            :key="candidate.id"
            class="panel candidate"
          >
            <h2>
              <label>
                <input
                  v-if="review.status === 'open'"
                  v-model="selection"
                  type="radio"
                  name="candidate"
                  :value="candidate.id"
                  :disabled="!canSelectType(candidate.entity.type)"
                />
                {{ candidate.entity.display_name }}
              </label>
            </h2>
            <p>
              {{
                candidate.entity.type === 'person' ? 'Человек' : 'Организация'
              }}
              · Относительный балл
              <span class="technical-value">{{ candidate.score }}</span>
            </p>
            <p v-if="canDecide && !canSelectType(candidate.entity.type)">
              Выбор недоступен для этого типа сущности.
            </p>
            <h3>Признаки</h3>
            <ul v-if="candidate.features.length">
              <li v-for="feature in candidate.features" :key="feature.code">
                {{ feature.label }} · {{ strengthLabels[feature.strength] }},
                {{ outcomeLabels[feature.outcome] }}
                <span v-if="showExplanation(feature)">
                  — {{ feature.explanation }}
                </span>
              </li>
            </ul>
            <p v-else>Признаки не указаны.</p>
            <h3>Конфликты</h3>
            <ul v-if="candidate.conflicts.length">
              <li v-for="conflict in candidate.conflicts" :key="conflict.code">
                <strong v-if="conflict.blocking">
                  Блокирует автоматический выбор.
                </strong>
                {{ conflict.explanation }}
              </li>
            </ul>
            <p v-else>Конфликты не указаны.</p>
          </div>
          <label v-if="canDecide">
            <input
              v-model="selection"
              type="radio"
              name="candidate"
              value="none_of_above"
            />
            Ни один кандидат не подходит
          </label>
          <p v-if="review.decision" role="status">
            {{
              review.decision.decision === 'none_of_above'
                ? 'Сохранено решение «Ни один кандидат не подходит».'
                : `Выбран кандидат «${selectedName ?? review.decision.candidate_id}».`
            }}
          </p>
        </fieldset>
        <div class="form-actions-row">
          <RouterLink
            v-if="
              review.status === 'decided' && isUuid(review.decision?.entity_id)
            "
            class="primary-action"
            :to="{
              name: 'entity-detail',
              params: {
                id: review.investigation_id,
                entityId: review.decision.entity_id,
              },
              state: { resolvedEntityId: review.decision.entity_id },
            }"
          >
            Открыть сущность
          </RouterLink>
          <p v-if="review.status === 'open' && !versionCanBeSubmitted">
            Версия проверки превышает диапазон отправки решения.
          </p>
          <button
            v-if="canDecide"
            class="primary-action"
            type="submit"
            :disabled="!selection || decisionDisabled"
          >
            {{ submitting ? 'Сохраняем…' : 'Сохранить решение' }}
          </button>
          <RouterLink
            class="secondary-action"
            :to="{
              name: 'investigation-status',
              params: { id: review.investigation_id },
            }"
          >
            {{ statusLinkLabel }}
          </RouterLink>
        </div>
      </form>
    </template>
  </section>
</template>

<style scoped>
.review-attributes {
  margin-top: 1rem;
}

.attribute-value {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.review-attributes dd span {
  display: block;
}

.review-form,
.review-form fieldset {
  display: grid;
  gap: 1rem;
  min-width: 0;
  padding: 0;
  border: 0;
}

.review-form legend {
  padding: 0;
  margin-bottom: 0.6rem;
  font-size: 1.17rem;
  font-weight: 600;
}

.candidate h3 {
  margin-top: 0.8rem;
  font-size: 1rem;
}

.candidate ul {
  padding-left: 1.3rem;
  list-style: disc;
}

.candidate {
  overflow-wrap: anywhere;
}
</style>
