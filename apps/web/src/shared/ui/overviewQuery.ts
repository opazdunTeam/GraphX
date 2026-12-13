import type { LocationQuery } from 'vue-router'

export function overviewQuery(query: LocationQuery) {
  return {
    ...query,
    open: undefined,
    source: undefined,
    record: undefined,
    timeline_card: undefined,
  }
}
