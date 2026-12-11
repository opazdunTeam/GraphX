<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'

import type { EntityDetails } from '@/shared/api'
import { ErrorState, EvidenceView, LoadingState } from '@/shared/ui'

import { useEntity } from './useEntity'

const route = useRoute()
const { options } = useRouter()
const entityId = computed(() => String(route.params.entityId))
const investigationId = computed(() => String(route.params.id))
const { entity, loading, error, reload } = useEntity(entityId)
const sourceNames = computed(
  () =>
    entity.value?.attributes.filter(({ predicate }) => predicate === 'name') ??
    [],
)
const otherAttributes = computed(
  () =>
    entity.value?.attributes.filter(({ predicate }) => predicate !== 'name') ??
    [],
)

const attributeLabels: ReadonlyMap<string, string> = new Map([
  ['jurisdiction', 'Юрисдикция'],
  ['date_of_birth', 'Дата рождения'],
  ['registration_date', 'Дата регистрации'],
])

function display(value: unknown) {
  return typeof value === 'string' ? value : JSON.stringify(value, null, 2)
}

type AttributeTime = EntityDetails['attributes'][number]['temporal']

function displayDate(
  date: string,
  precision: AttributeTime['valid_from_precision'],
) {
  switch (precision) {
    case 'year':
      return date.slice(0, 4)
    case 'month':
      return date.slice(0, 7)
    case 'approximate':
      return `примерно ${date}`
    default:
      return date
  }
}
</script>

<template>
  <section class="investigation-page" aria-labelledby="page-title">
    <header class="page-heading status-heading">
      <div>
        <p v-if="entity">
          Каноническая сущность ·
          {{ entity.type === 'person' ? 'Человек' : 'Организация' }}
        </p>
        <h1 id="page-title">
          {{ entity?.display_name ?? 'Карточка сущности' }}
        </h1>
      </div>
      <RouterLink
        class="secondary-action"
        :to="{
          name: 'investigation-status',
          params: { id: investigationId },
          state:
            options.history.state.resolvedEntityId === entityId
              ? { resolvedEntityId: entityId }
              : undefined,
        }"
      >
        К статусу расследования
      </RouterLink>
    </header>
    <LoadingState v-if="loading" label="Загружаем карточку сущности…" />
    <ErrorState
      v-if="error"
      :description="error.description"
      :request-id="error.requestId"
      retryable
      @retry="reload"
    />
    <template v-if="entity">
      <section class="panel entity-section" aria-labelledby="entity-names">
        <h2 id="entity-names">Имена и варианты из источников</h2>
        <p v-if="!entity.names.length && !sourceNames.length">
          Нет данных об именах в источниках.
        </p>
        <ul v-else class="entity-values">
          <li v-for="name in entity.names" :key="name.claim_id">
            <p class="entity-value">{{ name.raw }}</p>
            <p v-if="name.normalized !== name.raw" class="entity-value">
              Нормализованное имя: {{ name.normalized }}
            </p>
            <EvidenceView
              :claim-id="name.claim_id"
              :evidence-url="name.evidence_url"
            />
          </li>
          <li v-for="name in sourceNames" :key="name.claim_id">
            <p class="entity-value">{{ display(name.value) }}</p>
            <p>Источник: {{ name.source_code }}</p>
            <EvidenceView
              :claim-id="name.claim_id"
              :evidence-url="name.evidence_url"
            />
          </li>
        </ul>
      </section>
      <section
        class="panel entity-section"
        aria-labelledby="entity-identifiers"
      >
        <h2 id="entity-identifiers">Идентификаторы</h2>
        <p v-if="!entity.identifiers.length">Нет данных об идентификаторах.</p>
        <dl v-else class="status-details entity-values">
          <div
            v-for="identifier in entity.identifiers"
            :key="identifier.claim_id"
          >
            <dt>{{ identifier.type }}</dt>
            <dd>
              <p class="entity-value">{{ identifier.value }}</p>
              <p>Эмитент: {{ identifier.issuer ?? 'Не указан' }}</p>
              <p>Юрисдикция: {{ identifier.jurisdiction ?? 'Не указана' }}</p>
              <EvidenceView
                :claim-id="identifier.claim_id"
                :evidence-url="identifier.evidence_url"
              />
            </dd>
          </div>
        </dl>
      </section>
      <section class="panel entity-section" aria-labelledby="entity-attributes">
        <h2 id="entity-attributes">Утверждения источников</h2>
        <p v-if="!otherAttributes.length">Нет данных о других атрибутах.</p>
        <dl v-else class="status-details entity-values">
          <div v-for="attribute in otherAttributes" :key="attribute.claim_id">
            <dt>
              {{
                attributeLabels.get(attribute.predicate) ?? attribute.predicate
              }}
            </dt>
            <dd>
              <p class="entity-value">{{ display(attribute.value) }}</p>
              <p>Источник: {{ attribute.source_code }}</p>
              <p v-if="attribute.temporal.snapshot_at">
                Снимок на {{ attribute.temporal.snapshot_at }}
              </p>
              <p v-if="attribute.temporal.valid_from">
                Начало периода:
                {{
                  displayDate(
                    attribute.temporal.valid_from,
                    attribute.temporal.valid_from_precision,
                  )
                }}
              </p>
              <p v-if="attribute.temporal.valid_to">
                Конец периода (исключая):
                {{
                  displayDate(
                    attribute.temporal.valid_to,
                    attribute.temporal.valid_to_precision,
                  )
                }}
              </p>
              <EvidenceView
                :claim-id="attribute.claim_id"
                :evidence-url="attribute.evidence_url"
              />
            </dd>
          </div>
        </dl>
      </section>
    </template>
  </section>
</template>

<style scoped>
.entity-section {
  overflow-wrap: anywhere;
}

.entity-values {
  display: grid;
  gap: 1rem;
  margin-top: 0.8rem;
}

.entity-value {
  white-space: pre-wrap;
}
</style>
