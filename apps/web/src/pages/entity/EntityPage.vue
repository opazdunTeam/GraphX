<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'

import { hasEvidenceLink, isUuid, type EntityDetails } from '@/shared/api'
import {
  ErrorState,
  EvidenceView,
  InvestigationHeading,
  InvestigationNavigation,
  LoadingState,
} from '@/shared/ui'

import { useEntity } from './useEntity'
import NameEvidenceGroup from './NameEvidenceGroup.vue'

const route = useRoute()
const { options } = useRouter()
const entityId = computed(() => String(route.params.entityId))
const investigationId = computed(() => String(route.params.id))
const { entity, loading, error, reload } = useEntity(entityId)

function investigationState() {
  const resolvedEntityId = options.history.state.resolvedEntityId
  return isUuid(resolvedEntityId) ? { resolvedEntityId } : undefined
}

const sourceNames = computed(() => {
  const groups = new Map<
    string,
    { claimId: string; url: string; source?: string }[]
  >()
  function add(
    name: string,
    entry: { claimId: string; url: string; source?: string },
  ) {
    const items = groups.get(name) ?? []
    if (!items.some(({ claimId }) => claimId === entry.claimId))
      items.push(entry)
    groups.set(name, items)
  }
  for (const name of entity.value?.names ?? []) {
    add(name.raw, { claimId: name.claim_id, url: name.evidence_url })
  }
  for (const attribute of entity.value?.attributes ?? []) {
    if (attribute.predicate === 'name') {
      add(display(attribute.value), {
        claimId: attribute.claim_id,
        url: attribute.evidence_url,
        source: attribute.source_code,
      })
    }
  }
  return [...groups]
})
const otherAttributes = computed(
  () =>
    entity.value?.attributes.filter(({ predicate }) => predicate !== 'name') ??
    [],
)
const graphEvidence = computed(() => {
  const current = entity.value
  const snapshot = options.history.state.graphNodeEvidence
  if (
    !current ||
    !snapshot ||
    typeof snapshot !== 'object' ||
    Array.isArray(snapshot) ||
    snapshot.entityId !== current.id ||
    snapshot.investigationId !== investigationId.value ||
    !Array.isArray(snapshot.claims)
  )
    return []

  const shown = new Set(
    [...current.names, ...current.identifiers, ...current.attributes].map(
      ({ claim_id }) => claim_id,
    ),
  )
  return snapshot.claims.flatMap((claim) => {
    if (
      !claim ||
      typeof claim !== 'object' ||
      Array.isArray(claim) ||
      typeof claim.claim_id !== 'string' ||
      typeof claim.evidence_url !== 'string' ||
      typeof claim.source_code !== 'string' ||
      shown.has(claim.claim_id) ||
      !hasEvidenceLink(claim.claim_id, claim.evidence_url)
    )
      return []
    return [
      {
        id: claim.claim_id,
        url: claim.evidence_url,
        source: claim.source_code,
      },
    ]
  })
})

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
    <InvestigationHeading>
      <p v-if="entity">
        {{
          entity.type === 'person'
            ? 'Карточка человека'
            : 'Карточка организации'
        }}
      </p>
      <h1 id="page-title">
        {{ entity?.display_name ?? 'Карточка' }}
      </h1>
    </InvestigationHeading>
    <InvestigationNavigation
      :id="investigationId"
      active="entity"
      :entity-id="entityId"
    >
      <template #graph>
        <RouterLink
          :to="{
            name: 'investigation-graph',
            params: { id: investigationId },
            query: {
              ...route.query,
              selected: route.query.selected ?? `node:${entityId}`,
              entity: entityId,
            },
            state: investigationState(),
          }"
        >
          Граф
        </RouterLink>
      </template>
    </InvestigationNavigation>
    <LoadingState v-if="loading" label="Загружаем карточку сущности…" />
    <ErrorState
      v-if="error"
      :description="error.description"
      :request-id="error.requestId"
      retryable
      @retry="reload"
    />
    <template v-if="entity">
      <section
        v-if="graphEvidence.length"
        class="panel entity-section"
        aria-labelledby="graph-node-evidence"
      >
        <h2 id="graph-node-evidence">Доказательства узла графа</h2>
        <ul class="entity-values">
          <li v-for="claim in graphEvidence" :key="claim.id">
            <p>Источник: {{ claim.source }}</p>
            <EvidenceView :claim-id="claim.id" :evidence-url="claim.url" />
          </li>
        </ul>
      </section>
      <section class="panel entity-section" aria-labelledby="entity-names">
        <h2 id="entity-names">Имена и варианты из источников</h2>
        <p v-if="!sourceNames.length">Нет данных об именах в источниках.</p>
        <ul v-else class="entity-values">
          <li
            v-for="[name, evidence] in sourceNames"
            :key="
              JSON.stringify([name, evidence.map(({ claimId }) => claimId)])
            "
          >
            <p class="entity-value">{{ name }}</p>
            <NameEvidenceGroup
              v-if="evidence.length > 1"
              :references="evidence"
            />
            <EvidenceView
              v-else-if="evidence[0]"
              :claim-id="evidence[0].claimId"
              :evidence-url="evidence[0].url"
              :label="
                evidence[0].source
                  ? `Источник: ${evidence[0].source}`
                  : undefined
              "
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
  margin-bottom: 0.8rem;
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
