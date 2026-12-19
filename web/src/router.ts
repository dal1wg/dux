import { defineComponent } from 'vue';
import {
  createRouter,
  createWebHistory,
  type Router,
  type RouteRecordRaw,
  type RouterHistory,
} from 'vue-router';
import { isSameOriginPath } from '@/shared/format';
import { useSessionStore } from '@/stores/session';

declare module 'vue-router' {
  interface RouteMeta {
    capability?: keyof typeof FEATURE_ROUTES;
    action?: string;
    anyAction?: string[];
    public?: boolean;
  }
}

const EmptyHome = defineComponent({
  name: 'EmptyHome',
  render: () => null,
});

/**
 * Feature route groups are registered only when the server feature switch is enabled
 * (capability) AND the caller holds one of the real x-role-actions (permission).
 * Permissions and feature switches are distinct gates: either one hides the route.
 */
export const FEATURE_ROUTES: Record<string, RouteRecordRaw[]> = {
  system: [
    {
      path: '/system',
      name: 'system-status',
      component: () => import('@/features/system/StatusPage.vue'),
      meta: { capability: 'system', action: 'system.status.read' },
    },
  ],
  access: [
    {
      path: '/system/access',
      name: 'system-access',
      component: () => import('@/features/system/AccessPage.vue'),
      meta: { capability: 'access', anyAction: ['roles.read', 'audit.read'] },
    },
  ],
  hosts: [
    {
      path: '/hosts',
      name: 'hosts',
      component: () => import('@/features/hosts/HostsPage.vue'),
      meta: { capability: 'hosts', action: 'host.read' },
    },
  ],
  discovery: [
    {
      path: '/discoveries/:id',
      name: 'discovery-detail',
      component: () => import('@/features/discovery/DiscoveryPage.vue'),
      meta: { capability: 'discovery', action: 'discovery.read' },
    },
    {
      path: '/candidates/:id',
      name: 'candidate-review',
      component: () => import('@/features/discovery/ReviewPage.vue'),
      meta: { capability: 'discovery', action: 'candidate.read' },
    },
  ],
  runs: [
    {
      path: '/runs/:id',
      name: 'run-detail',
      component: () => import('@/features/runs/RunPage.vue'),
      meta: { capability: 'runs', action: 'run.read' },
    },
  ],
  clusters: [
    {
      path: '/clusters',
      name: 'clusters',
      component: () => import('@/features/clusters/ClusterList.vue'),
      meta: { capability: 'clusters', action: 'cluster.read' },
    },
    {
      path: '/clusters/:id',
      name: 'cluster-detail',
      component: () => import('@/features/clusters/ClusterPage.vue'),
      meta: { capability: 'clusters', action: 'cluster.read' },
    },
  ],
};

export const STATIC_ROUTES: RouteRecordRaw[] = [
  {
    path: '/login',
    name: 'login',
    component: () => import('@/features/auth/LoginPage.vue'),
    meta: { public: true },
  },
  {
    path: '/change-password',
    name: 'change-password',
    component: () => import('@/features/auth/ChangePasswordPage.vue'),
    meta: { public: true },
  },
  {
    path: '/',
    name: 'home',
    component: EmptyHome,
  },
  {
    path: '/forbidden',
    name: 'forbidden',
    component: () => import('@/shared/ForbiddenPage.vue'),
  },
  {
    path: '/:pathMatch(.*)*',
    name: 'not-found',
    component: () => import('@/shared/NotFoundPage.vue'),
  },
];

const installedByRouter = new WeakMap<Router, Map<string, Array<() => void>>>();

export function syncFeatureRoutes(router: Router, capabilities: Record<string, boolean>): void {
  let installed = installedByRouter.get(router);
  if (!installed) {
    installed = new Map();
    installedByRouter.set(router, installed);
  }
  for (const [capability, routes] of Object.entries(FEATURE_ROUTES)) {
    const enabled = capabilities[capability] === true;
    const current = installed.get(capability);
    if (enabled && !current) {
      const removers = routes.map((route) => router.addRoute(route));
      installed.set(capability, removers);
    } else if (!enabled && current) {
      for (const remove of current) remove();
      installed.delete(capability);
    }
  }
}

export function createAppRouter(history?: RouterHistory): Router {
  const router = createRouter({
    history: history ?? createWebHistory(),
    routes: [...STATIC_ROUTES],
  });

  router.beforeEach(async (to) => {
    const session = useSessionStore();

    if (to.name === 'login') {
      if (!session.authenticated) return true;
      if (session.mustChangePassword) return { name: 'change-password' };
      const redirect = typeof to.query.redirect === 'string' ? to.query.redirect : '';
      if (isSameOriginPath(redirect) && !redirect.startsWith('/login')) return redirect;
      return session.homePath();
    }

    if (!session.authenticated) {
      const restored = await session.restore();
      if (!restored || !session.authenticated) {
        return {
          name: 'login',
          query: to.fullPath && to.fullPath !== '/' ? { redirect: to.fullPath } : {},
        };
      }
      if (session.mustChangePassword) {
        return to.name === 'change-password'
          ? true
          : { name: 'change-password', replace: true };
      }
      // Re-resolve so routes added for the server capability take effect.
      return { path: to.path, query: to.query, hash: to.hash, replace: true };
    }

    if (session.mustChangePassword) {
      return to.name === 'change-password' ? true : { name: 'change-password', replace: true };
    }

    if (to.name === 'change-password') {
      return session.homePath();
    }

    if (to.name === 'home') {
      return session.homePath();
    }

    if (to.meta.capability && session.capabilities[to.meta.capability] !== true) {
      return { name: 'forbidden' };
    }
    const anyAction = to.meta.anyAction;
    if (anyAction && !anyAction.some((action) => session.can(action))) {
      return { name: 'forbidden' };
    }
    if (to.meta.action && !session.can(to.meta.action)) {
      return { name: 'forbidden' };
    }
    return true;
  });

  return router;
}

export function bindRouterToSession(router: Router, session: ReturnType<typeof useSessionStore>): void {
  session.bindCapabilitiesHandler((caps) => {
    syncFeatureRoutes(router, caps);
    if (session.authenticated && !caps.discovery && router.currentRoute.value.meta.capability === 'discovery') {
      void router.replace({ name: 'forbidden', query: { reason: 'discovery-disabled' } });
    }
  });
  session.bindSessionEndHandler((reason) => {
    const currentName = router.currentRoute.value.name;
    const fullPath = router.currentRoute.value.fullPath;
    syncFeatureRoutes(router, {});
    if (!currentName) return;
    if (reason === 'unauthorized') {
      const redirect = isSameOriginPath(fullPath) && !fullPath.startsWith('/login') ? fullPath : undefined;
      if (currentName !== 'login') {
        void router.replace({ name: 'login', query: redirect ? { redirect } : {} });
      }
    } else if (currentName !== 'login') {
      void router.replace({ name: 'login' });
    }
  });
  session.bindPasswordRequiredHandler(() => {
    if (router.currentRoute.value.name !== 'change-password') {
      void router.replace({ name: 'change-password' });
    }
  });
}
