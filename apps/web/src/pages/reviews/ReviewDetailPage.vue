<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { RouterLink, useRoute } from 'vue-router'

import { isUuid, type MatchReview } from '@/shared/api'
import {
  ErrorState,
  EvidenceView,
  InvestigationHeading,
  InvestigationNavigation,
  LoadingState,
  overviewQuery,
} from '@/shared/ui'

import { useReviewDetail } from './useReviews'
import ReviewContext from './ReviewContext.vue'

const route = useRoute()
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
  revert,
} = useReviewDetail(id)
const showRevertForm = ref(false)
const revertReason = ref('')
watch([id, () => review.value?.lock_version], () => {
  showRevertForm.value = false
  revertReason.value = ''
})
const canSubmitRevert = computed(
  () =>
    !submitting.value &&
    !needsReload.value &&
    versionCanBeSubmitted.value &&
    /[^\p{White_Space}]/u.test(revertReason.value) &&
    !revertReason.value.includes('\0') &&
    Array.from(revertReason.value).length <= 2000,
)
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
    review.value.source_active !== false &&
    review.value.investigation_running !== false &&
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
const confirmedEntity = computed(
  () => review.value?.decision?.entity_id ?? undefined,
)
const lastDecisionWasRevert = computed(
  () => review.value?.decision_history?.at(-1)?.decision === 'revert',
)
const reviewTitle = computed(() => {
  const record = review.value?.source_record
  if (review.value?.status !== 'open' || !record) return 'Проверка совпадения'
  const type = record.confirmed_officer_type ?? record.record_type
  return type === 'person'
    ? 'Это тот же человек?'
    : type === 'organization'
      ? 'Это та же организация?'
      : 'Проверка совпадения'
})
const officerTypeBasisClaimId = computed(() => {
  const record = review.value?.source_record
  const claimId = record?.officer_type_basis_claim_id
  return record?.confirmed_officer_type && isUuid(claimId) ? claimId : undefined
})
const basisIsAttribute = computed(() =>
  review.value?.source_record.attributes.some(
    ({ claim_id }) => claim_id === officerTypeBasisClaimId.value,
  ),
)
const externalBasis = computed(() => {
  const href = review.value?.source_record.officer_type_basis_url
  if (!href) return undefined
  try {
    const url = new URL(href)
    if (url.protocol === 'https:' && !url.username && !url.password) return href
  } catch {
    return undefined
  }
  return undefined
})

const outcomeLabels = {
  match: 'Совпадает',
  mismatch: 'Различается',
  unknown: 'Недостаточно данных',
}

function canSelectType(type: string) {
  const record = review.value?.source_record
  return type === (record?.confirmed_officer_type ?? record?.record_type)
}

type ReviewAttribute = MatchReview['source_record']['attributes'][number]

const recordNameFallback = computed(() => {
  const record = review.value?.source_record
  const name = record?.display_name?.trim()
  if (
    !name ||
    record?.attributes.some(
      (attribute) =>
        attribute.predicate === 'name' &&
        attributeValue(attribute).trim() === name,
    )
  )
    return undefined
  return name
})

const sourceLabel = computed(() => {
  const record = review.value?.source_record
  if (record?.source_code === 'icij') return 'ICIJ Offshore Leaks'
  if (record?.source_code === 'kase') return 'KASE'
  return record?.source_code
})

const sourceReference = computed(() => {
  const record = review.value?.source_record
  if (!record?.external_id) return undefined
  return record.source_code === 'kase' && record.record_type === 'organization'
    ? `тикер «${record.external_id}»`
    : `запись ${record.external_id}`
})

const hasExactNameCandidate = computed(() =>
  review.value?.candidates.some(
    (candidate) =>
      canSelectType(candidate.entity.type) &&
      candidate.features.some(
        (feature) =>
          feature.code === 'exact_name' && feature.outcome === 'match',
      ),
  ),
)
const hasConfirmedEvidenceCandidate = computed(() =>
  review.value?.candidates.some((candidate) =>
    candidate.features.some(
      ({ code, outcome }) =>
        (code === 'repeated_kase_person' ||
          code === 'repeated_icij_officer' ||
          code === 'repeated_kase_issuer') &&
        outcome === 'match',
    ),
  ),
)
const candidateNameCounts = computed(() => {
  const counts = new Map<string, number>()
  for (const { entity } of review.value?.candidates ?? []) {
    counts.set(entity.display_name, (counts.get(entity.display_name) ?? 0) + 1)
  }
  return counts
})
function isSharedName(name: string) {
  return (candidateNameCounts.value.get(name) ?? 0) > 1
}

function attributeLabel({ predicate, identifier_type }: ReviewAttribute) {
  if (identifier_type) return `Идентификатор (${identifier_type})`
  if (predicate === 'name')
    return review.value?.source_record.record_type === 'organization'
      ? 'Название'
      : 'Имя'
  if (predicate === 'jurisdiction') return 'Юрисдикция'
  if (predicate === 'date_of_birth') return 'Дата рождения'
  if (predicate === 'registration_date') return 'Дата регистрации'
  if (predicate === 'expected_organization_role') return 'Ожидаемая должность'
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
    await nextTick()
    document.getElementById('decision-saved')?.focus()
  }
}

async function undo() {
  if (!canSubmitRevert.value) return
  if (await revert(revertReason.value)) {
    await nextTick()
    document.getElementById('decision-reverted')?.focus()
  }
}
</script>

<template>
  <section class="investigation-page" aria-labelledby="page-title">
    <InvestigationHeading>
      <h1 id="page-title">
        {{ reviewTitle }}
      </h1>
      <template v-if="review" #action>
        <RouterLink
          class="secondary-action"
          :to="{
            name: 'investigation-reviews',
            params: { id: review.investigation_id },
            query: route.query,
          }"
        >
          К списку проверок
        </RouterLink>
      </template>
    </InvestigationHeading>
    <InvestigationNavigation
      v-if="review"
      :id="review.investigation_id"
      active="reviews"
      :entity-id="confirmedEntity"
    />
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
      :title="submitError.title"
      :description="submitError.description"
      :request-id="submitError.requestId"
    />
    <template v-if="review">
      <section
        v-if="review.decision"
        class="panel decision-result"
        aria-labelledby="decision-saved"
      >
        <div>
          <h2 id="decision-saved" tabindex="-1">Решение сохранено</h2>
          <p>
            {{
              review.decision.decision === 'none_of_above'
                ? 'Создана новая карточка.'
                : selectedName
                  ? `Запись связана с карточкой «${selectedName}».`
                  : 'Запись связана с выбранной карточкой.'
            }}
          </p>
        </div>
        <RouterLink
          v-if="isUuid(confirmedEntity)"
          class="primary-action"
          :to="{
            name: 'entity-detail',
            params: { id: review.investigation_id, entityId: confirmedEntity },
            query: route.query,
            state: { resolvedEntityId: confirmedEntity },
          }"
        >
          Открыть карточку
        </RouterLink>
        <button
          v-if="!showRevertForm"
          class="secondary-action"
          type="button"
          :disabled="submitting || needsReload || !versionCanBeSubmitted"
          @click="showRevertForm = true"
        >
          Отменить решение
        </button>
        <form v-else class="revert-form" @submit.prevent="undo">
          <p>
            Запись будет отвязана от карточки. Данные с другими подтверждениями
            останутся.
            {{
              review.source_active === false
                ? 'Исходные доказательства архивной записи останутся доступны.'
                : review.investigation_running === false
                  ? 'Исходные доказательства останутся доступны в завершённом расследовании.'
                  : 'В активном расследовании можно будет выбрать карточку заново.'
            }}
          </p>
          <label for="revert-reason">Причина отмены (до 2000 символов)</label>
          <textarea
            id="revert-reason"
            v-model="revertReason"
            required
            rows="3"
            :disabled="submitting"
          />
          <div class="form-actions-row">
            <button
              type="submit"
              class="primary-action"
              :disabled="!canSubmitRevert"
            >
              {{ submitting ? 'Отменяем…' : 'Подтвердить отмену' }}
            </button>
            <button
              type="button"
              class="secondary-action"
              :disabled="submitting"
              @click="showRevertForm = false"
            >
              Сохранить решение
            </button>
          </div>
        </form>
      </section>
      <p v-if="lastDecisionWasRevert" id="decision-reverted" tabindex="-1">
        Решение отменено. Проверка снова открыта.
      </p>
      <p v-if="review.status === 'open' && review.source_active === false">
        Запись относится к архивному результату обработки. Её доказательства
        доступны на этой странице.
      </p>
      <p
        v-else-if="
          review.status === 'open' && review.investigation_running === false
        "
      >
        Расследование завершилось. Исходные доказательства доступны на этой
        странице.
      </p>
      <section class="panel" aria-labelledby="record-title">
        <h2 id="record-title">Исходная запись</h2>
        <dl class="status-details">
          <div v-if="recordNameFallback">
            <dt>
              {{
                review.source_record.record_type === 'organization'
                  ? 'Название'
                  : 'Имя'
              }}
            </dt>
            <dd class="attribute-value">{{ recordNameFallback }}</dd>
          </div>
          <div>
            <dt>Источник</dt>
            <dd class="technical-value">
              {{ sourceLabel }}
              <span v-if="sourceReference"> · {{ sourceReference }} </span>
            </dd>
          </div>
          <div v-if="review.source_record.confirmed_officer_type">
            <dt>Тип записи подтверждён: человек</dt>
            <dd class="attribute-value">
              <p v-if="review.source_record.officer_type_reason">
                {{ review.source_record.officer_type_reason }}
              </p>
              <EvidenceView
                v-if="officerTypeBasisClaimId"
                :claim-id="officerTypeBasisClaimId"
                :evidence-url="`/api/v1/claims/${officerTypeBasisClaimId}/evidence`"
                :label="
                  basisIsAttribute
                    ? 'Доказательство и основание выбора типа'
                    : 'Основание выбора типа'
                "
              />
              <a
                v-if="externalBasis"
                :href="externalBasis"
                target="_blank"
                rel="noopener noreferrer"
              >
                Открыть внешний источник
              </a>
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
                v-if="attribute.claim_id !== officerTypeBasisClaimId"
                :claim-id="attribute.claim_id"
                :evidence-url="attribute.evidence_url"
              />
            </dd>
          </div>
        </dl>
      </section>

      <ReviewContext
        :key="`${review.id}:${review.lock_version}`"
        :review="review"
      />
      <form class="review-form" @submit.prevent="save">
        <fieldset :disabled="decisionDisabled">
          <legend>
            {{
              canDecide
                ? 'К какой карточке относится запись?'
                : 'Все найденные варианты'
            }}
          </legend>
          <p v-if="canDecide && hasConfirmedEvidenceCandidate">
            Эта запись источника уже связана с существующими карточками.
            Выберите карточку, которую нужно использовать в расследовании.
          </p>
          <p v-else-if="canDecide && review.candidates.length">
            Выберите существующую карточку, если запись описывает того же
            человека или организацию.
          </p>
          <p v-if="!review.candidates.length">Похожих карточек не найдено.</p>
          <div
            v-for="candidate in review.candidates"
            :key="candidate.id"
            class="panel candidate"
            :class="{
              'candidate-selected': candidate.id === selection,
              'candidate-selectable':
                !decisionDisabled && canSelectType(candidate.entity.type),
            }"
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
            </p>
            <p v-if="canDecide && !canSelectType(candidate.entity.type)">
              Тип карточки отличается от типа исходной записи.
            </p>
            <h3 v-if="candidate.conflicts.length">Расхождения</h3>
            <ul v-if="candidate.conflicts.length">
              <li v-for="conflict in candidate.conflicts" :key="conflict.code">
                <strong v-if="conflict.blocking">
                  Требует ручной проверки.
                </strong>
                {{ conflict.explanation }}
              </li>
            </ul>
            <ul v-if="candidate.features.length" class="matching-signals">
              <li v-for="feature in candidate.features" :key="feature.code">
                {{ feature.label }} · {{ outcomeLabels[feature.outcome] }}
                <span v-if="showExplanation(feature)">
                  — {{ feature.explanation }}
                </span>
              </li>
            </ul>
            <RouterLink
              v-if="isSharedName(candidate.entity.display_name)"
              class="candidate-card-link"
              :to="{
                name: 'entity-detail',
                params: {
                  id: review.investigation_id,
                  entityId: candidate.entity.id,
                },
              }"
              target="_blank"
              rel="noopener"
            >
              Открыть карточку и источники
            </RouterLink>
          </div>
          <label
            v-if="canDecide && !hasConfirmedEvidenceCandidate"
            class="panel new-card-choice"
          >
            <input
              v-model="selection"
              type="radio"
              name="candidate"
              value="none_of_above"
            />
            <span>
              <strong>Создать новую карточку</strong>
              <small>
                {{
                  hasExactNameCandidate
                    ? 'Уже есть карточка с таким именем. Продолжайте, если это другой человек или организация.'
                    : 'Добавить в граф отдельного человека или организацию.'
                }}
              </small>
            </span>
          </label>
        </fieldset>
        <div
          v-if="review.status === 'open'"
          class="form-actions-row review-actions"
        >
          <p v-if="review.status === 'open' && !versionCanBeSubmitted">
            Не удалось проверить версию записи. Обновите страницу.
          </p>
          <button
            v-if="canDecide"
            class="primary-action"
            type="submit"
            :disabled="!selection || decisionDisabled"
          >
            {{
              submitting
                ? 'Сохраняем…'
                : selection === 'none_of_above'
                  ? 'Создать карточку'
                  : selection
                    ? 'Связать с выбранной карточкой'
                    : 'Выберите карточку'
            }}
          </button>
          <RouterLink
            class="secondary-action"
            :to="{
              name: 'investigation-status',
              params: { id: review.investigation_id },
              query: overviewQuery(route.query),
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
  position: relative;
  overflow-wrap: anywhere;
}
.candidate-selectable label::after {
  position: absolute;
  inset: 0;
  border-radius: inherit;
  content: '';
  cursor: pointer;
}
.candidate-selectable:hover {
  border-color: var(--blue);
}
.candidate-card-link {
  position: relative;
}
.candidate-selected {
  border-color: var(--blue);
}
.matching-signals {
  margin-block: 0.6rem;
}
.review-actions {
  position: sticky;
  bottom: 0;
  z-index: 1;
  padding: 0.7rem 0;
  background: var(--surface);
}
.new-card-choice,
.decision-result {
  display: flex;
  gap: 0.75rem;
  align-items: flex-start;
}
.new-card-choice small {
  display: block;
  color: var(--muted);
}
.decision-result {
  justify-content: space-between;
  flex-wrap: wrap;
  margin-bottom: 1rem;
}
.revert-form {
  display: grid;
  gap: 0.75rem;
  width: 100%;
}
</style>
