import { createRouter, createWebHistory } from 'vue-router'

import EntityPage from '@/pages/entity/EntityPage.vue'
import InvestigationGraphPage from '@/pages/graph/InvestigationGraphPage.vue'
import HomePage from '@/pages/home/HomePage.vue'
import InvestigationStatusPage from '@/pages/investigation/InvestigationStatusPage.vue'
import ReviewDetailPage from '@/pages/reviews/ReviewDetailPage.vue'
import ReviewListPage from '@/pages/reviews/ReviewListPage.vue'
import InvestigationTimelinePage from '@/pages/timeline/InvestigationTimelinePage.vue'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    {
      path: '/',
      name: 'home',
      component: HomePage,
    },
    {
      path: '/investigations/:id/status',
      name: 'investigation-status',
      component: InvestigationStatusPage,
    },
    {
      path: '/investigations/:id/reviews',
      name: 'investigation-reviews',
      component: ReviewListPage,
    },
    {
      path: '/investigations/:id/graph',
      name: 'investigation-graph',
      component: InvestigationGraphPage,
    },
    {
      path: '/investigations/:id/timeline',
      name: 'investigation-timeline',
      component: InvestigationTimelinePage,
    },
    {
      path: '/investigations/:id/entities/:entityId',
      name: 'entity-detail',
      component: EntityPage,
    },
    {
      path: '/reviews/:reviewId',
      name: 'review-detail',
      component: ReviewDetailPage,
    },
  ],
})
