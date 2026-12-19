import { createApp } from 'vue';
import { createPinia } from 'pinia';
import ElementPlus from 'element-plus';
import 'element-plus/dist/index.css';
import './styles.css';
import App from './App.vue';
import { bindRouterToSession, createAppRouter } from './router';
import { useSessionStore } from './stores/session';

async function bootstrap() {
  if (import.meta.env.VITE_USE_MOCK === 'true') {
    const { startMockWorker } = await import('./mocks/browser');
    await startMockWorker();
  }
  const app = createApp(App);
  const pinia = createPinia();
  app.use(pinia);
  const session = useSessionStore(pinia);
  const router = createAppRouter();
  bindRouterToSession(router, session);
  app.use(router);
  app.use(ElementPlus);
  app.mount('#app');
}

void bootstrap();
