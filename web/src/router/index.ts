import { createRouter, createWebHistory } from 'vue-router'
import DashboardView from '@/views/DashboardView.vue'
import NodesView from '@/views/NodesView.vue'
import RoamingView from '@/views/RoamingView.vue'
import RoutesView from '@/views/RoutesView.vue'
import SettingsView from '@/views/SettingsView.vue'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', name: 'dashboard', component: DashboardView },
    { path: '/roaming', name: 'roaming', component: RoamingView },
    { path: '/nodes', name: 'nodes', component: NodesView },
    { path: '/routes', name: 'routes', component: RoutesView },
    { path: '/settings', name: 'settings', component: SettingsView }
  ]
})
