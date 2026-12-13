<script setup lang="ts">
import { computed } from 'vue'

import type { TimelineItem } from '@/shared/api'
import { EvidenceView } from '@/shared/ui'

const props = defineProps<{ item: TimelineItem }>()
const kindLabels = {
  event: 'Событие',
  interval: 'Период действия',
  snapshot: 'Снимок',
} satisfies Record<TimelineItem['kind'], string>

const dayFormat = new Intl.DateTimeFormat('ru-RU', {
  dateStyle: 'long',
  timeZone: 'UTC',
})
const monthFormat = new Intl.DateTimeFormat('ru-RU', {
  month: 'long',
  year: 'numeric',
  timeZone: 'UTC',
})

function formatCalendarDate(value: string, format: Intl.DateTimeFormat) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  const era = date.getUTCFullYear() <= 0 ? ' до н. э.' : ''
  return format.format(date) + era
}

function formatDate(
  value: string | null,
  precision: TimelineItem['event_date_precision'],
) {
  if (!value) return 'Неизвестно'
  if (precision === 'year') {
    return value.startsWith('0000-')
      ? '1 год до н. э.'
      : `${value.slice(0, 4)} год`
  }
  const format = precision === 'month' ? monthFormat : dayFormat
  const date = formatCalendarDate(value, format)
  return precision === 'approximate' ? `примерно ${date}` : date
}

const temporal = computed(() => props.item.temporal)
const showBounds = computed(
  () =>
    props.item.kind === 'interval' ||
    (props.item.kind === 'event' &&
      !!(temporal.value.valid_from || temporal.value.valid_to)),
)
const exactBounds = computed(
  () =>
    temporal.value.valid_from_precision === 'day' &&
    temporal.value.valid_to_precision === 'day',
)
</script>

<template>
  <li class="panel timeline-entry" :class="`timeline-${item.kind}`">
    <div class="timeline-kind">{{ kindLabels[item.kind] }}</div>
    <h2>{{ item.title }}</h2>
    <p class="timeline-participants">
      {{ item.subject.display_name
      }}<template v-if="item.related_entity">
        · {{ item.related_entity.display_name }}
      </template>
    </p>

    <dl v-if="item.kind === 'event'" class="timeline-dates">
      <div>
        <dt>Дата события</dt>
        <dd>{{ formatDate(item.event_date, item.event_date_precision) }}</dd>
      </div>
    </dl>
    <dl v-if="item.kind === 'snapshot'" class="timeline-dates">
      <div>
        <dt>Подтверждено на дату</dt>
        <dd v-if="temporal.snapshot_at">
          <time :datetime="temporal.snapshot_at">
            {{ formatCalendarDate(temporal.snapshot_at, dayFormat) }}
          </time>
        </dd>
      </div>
    </dl>
    <dl
      v-if="showBounds"
      class="timeline-dates timeline-bounds"
      :class="{ 'exact-bounds': item.kind === 'interval' && exactBounds }"
    >
      <div>
        <dt>Начало действия</dt>
        <dd>
          {{ formatDate(temporal.valid_from, temporal.valid_from_precision) }}
        </dd>
      </div>
      <div>
        <dt>Конец действия (не включительно)</dt>
        <dd>
          {{ formatDate(temporal.valid_to, temporal.valid_to_precision) }}
        </dd>
      </div>
    </dl>

    <div
      v-for="reference in item.evidence"
      :key="reference.claim_id"
      class="timeline-source"
    >
      <p>Источник: {{ reference.source_code }}</p>
      <EvidenceView
        :claim-id="reference.claim_id"
        :evidence-url="reference.evidence_url"
      />
    </div>
  </li>
</template>

<style scoped>
.timeline-entry {
  position: relative;
  overflow-wrap: anywhere;
  margin-inline-start: 1.65rem;
  --marker: var(--blue-dark);
}
.timeline-interval {
  --marker: var(--green);
}
.timeline-snapshot {
  --marker: var(--amber-ink);
}
.timeline-entry::before {
  content: '';
  position: absolute;
  inset-inline-start: -1.65rem;
  inset-block-start: 1.35rem;
  width: 0.75rem;
  height: 0.75rem;
  border: 2px solid var(--marker);
  border-radius: 50%;
}
.timeline-event::before {
  background: var(--marker);
}
.timeline-interval::before {
  border-radius: 2px;
  height: 0.35rem;
  background: var(--marker);
}
.timeline-snapshot::before {
  border-radius: 2px;
  transform: rotate(45deg);
}
.timeline-kind {
  color: var(--marker);
  font-size: 0.875rem;
  font-weight: 650;
}
.timeline-participants,
.timeline-source > p,
.timeline-dates dt {
  color: var(--muted);
}
.timeline-dates {
  display: flex;
  flex-wrap: wrap;
  gap: 0.6rem 1.5rem;
  margin-block: 0.75rem;
  font-size: 0.9rem;
}
.timeline-dates dd {
  font-weight: 600;
}
.exact-bounds {
  width: fit-content;
  padding-block-start: 0.35rem;
  border-block-start: 3px solid var(--marker);
}
.timeline-source {
  margin-block-start: 0.6rem;
}
</style>
