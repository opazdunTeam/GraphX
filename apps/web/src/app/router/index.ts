import { createRouter, createWebHistory } from 'vue-router'

import HomePage from '@/pages/home/HomePage.vue'
import InvestigationStatusPage from '@/pages/investigation/InvestigationStatusPage.vue'
import ReviewDetailPage from '@/pages/reviews/ReviewDetailPage.vue'
import ReviewListPage from '@/pages/reviews/ReviewListPage.vue'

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
      path: '/reviews/:reviewId',
      name: 'review-detail',
      component: ReviewDetailPage,
    },
  ],
})
