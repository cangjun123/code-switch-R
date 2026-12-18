import { createRouter, createWebHashHistory } from 'vue-router'
import MainPage from '../components/Main/Index.vue'
import ApiKeysPage from '../components/ApiKeys/Index.vue'
import LogsPage from '../components/Logs/Index.vue'
import GeneralPage from '../components/General/Index.vue'
import SpeedTestPage from '../components/SpeedTest/Index.vue'
import ConsolePage from '../components/Console/Index.vue'
import AvailabilityPage from '../components/Availability/Index.vue'

const routes = [
  { path: '/', component: MainPage },
  { path: '/keys', component: ApiKeysPage },
  { path: '/logs', component: LogsPage },
  { path: '/availability', component: AvailabilityPage },
  { path: '/speedtest', component: SpeedTestPage },
  { path: '/console', component: ConsolePage },
  { path: '/settings', component: GeneralPage },
  // Pure Cloud Web Relay Mode: redirect all desktop-local-only legacy routes to home
  { path: '/prompts', redirect: '/' },
  { path: '/env', redirect: '/' },
  { path: '/mcp', redirect: '/' },
  { path: '/skill', redirect: '/' },
  { path: '/tray', redirect: '/' },
]

export default createRouter({
  history: createWebHashHistory(),
  routes,
})
