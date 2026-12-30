import { useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { createBrowserRouter, Navigate, Route, RouterProvider, Routes, useLocation, useNavigate } from "react-router-dom";

import { getRuntimeRouterBasename } from "@/api/runtime/shared";
import { AccessGate } from "@/components/access/access-gate";
import { RouteErrorBoundary } from "@/components/errors/boundaries";
import { RetryableLazyRoute } from "@/components/errors/retryable-lazy-route";
import { StartupReadySignal } from "@/components/startup/startup-ready-signal";
import { type LazySurfaceLoader } from "@/lib/lazy-retry";
import { defaultWorkspaceRoute, isWorkspaceThreadPath, settingsEntry, SettingsRouteContext, WorkspaceReturnContext } from "@/lib/workspace-route";

// P1-10：路由级 lazy 元素持有模块级稳定 loader 引用，RetryableLazyRoute 才能在
// 手动重试时重建 lazy 组件（受上限 + 递增退避约束），而不是无界重载。
const loadLandingPage: LazySurfaceLoader = () =>
  import("@/pages/landing-page").then((module) => ({
    default: module.LandingPage,
  }));
const loadLogsPage: LazySurfaceLoader = () =>
  import("@/pages/logs-page").then((module) => ({
    default: module.LogsPage,
  }));
const loadUsageAnalyticsPage: LazySurfaceLoader = () =>
  import("@/pages/usage-analytics-page").then((module) => ({
    default: module.UsageAnalyticsPage,
  }));
const loadWorkspacePage: LazySurfaceLoader = () =>
  import("@/pages/workspace-page").then((module) => ({
    default: module.WorkspacePage,
  }));

// 根路由已改为直达默认工作台，原根路由页面（Landing）迁移到 /about。
const aboutRoute = "/about";

// 只记本次 SPA 中最近的工作台地址。独立页之间跳转、筛选、看明细都不覆盖它；
// 直接打开独立页则回新聊天，不读取其他标签页的会话，也不把会话 ID 放进分享链接。
function WorkspaceRoutes({ children }: { children: ReactNode }) {
  const location = useLocation();
  const navigate = useNavigate();
  const [workspace, setWorkspace] = useState<typeof location | null>(null);
  if (isWorkspaceThreadPath(location.pathname) && workspace !== location) {
    setWorkspace(location);
  }
  const path = workspace?.pathname ?? defaultWorkspaceRoute;
  const section = settingsEntry(location.pathname);
  const overlay = section ? {
    section,
    search: location.search,
    close: () => {
      if (workspace && location.state?.fromWorkspace) void navigate(-1);
      else void navigate(workspace ?? path, { replace: true, state: workspace?.state });
    },
    replaceSearch: (search: string) => {
      void navigate({ pathname: location.pathname, search }, { replace: true, state: location.state });
    },
  } : null;

  // 始终传 location，保证开关弹窗时 Routes 的组件树不变，保留原线程、草稿和滚动位置。
  return (
    <WorkspaceReturnContext.Provider value={path}>
      <SettingsRouteContext.Provider value={overlay}>
        <Routes location={overlay ? workspace ?? path : location}>{children}</Routes>
      </SettingsRouteContext.Provider>
    </WorkspaceReturnContext.Provider>
  );
}

// 数据路由提供导航拦截：浏览器后退与点击关闭都经过设置窗口的草稿保护。
const router = createBrowserRouter([{ path: "*", Component: AppRoutes }], {
  basename: getRuntimeRouterBasename() || "/",
});

export default function App() {
  return <RouterProvider router={router} />;
}

function AppRoutes() {
  return (
    <>
      <RouteErrorBoundary>
        <AccessGate>
          <WorkspaceRoutes>
          <Route
            path="/"
            element={<Navigate to={defaultWorkspaceRoute} replace />}
          />
          <Route
            path={aboutRoute}
            element={
              <RetryableLazyRoute
                fallback={<AppRouteFallback />}
                loader={loadLandingPage}
              />
            }
          />
          <Route
            path="/logs"
            element={
              <RetryableLazyRoute
                fallback={<AppRouteFallback />}
                loader={loadLogsPage}
              />
            }
          />
          <Route
            path="/usage"
            element={
              <RetryableLazyRoute
                fallback={<AppRouteFallback />}
                loader={loadUsageAnalyticsPage}
              />
            }
          />
          <Route
            path="/usage/sessions/:sessionId"
            element={
              <RetryableLazyRoute
                fallback={<AppRouteFallback />}
                loader={loadUsageAnalyticsPage}
              />
            }
          />
          <Route
            path="/analytics"
            element={
              <RetryableLazyRoute
                fallback={<AppRouteFallback />}
                loader={loadUsageAnalyticsPage}
              />
            }
          />
          <Route
            path="/workspace"
            element={<Navigate to={defaultWorkspaceRoute} replace />}
          />
          <Route
            path="/workspace/chats"
            element={<Navigate to={defaultWorkspaceRoute} replace />}
          />
          <Route
            path="/workspace/sessions"
            element={<Navigate to={defaultWorkspaceRoute} replace />}
          />
          <Route
            path="/workspace/restore"
            element={<Navigate to="/workspace/sessions" replace />}
          />
          <Route
            path="/workspace/restore/:sessionId"
            element={
              <RetryableLazyRoute
                fallback={<AppRouteFallback />}
                loader={loadWorkspacePage}
              />
            }
          />
          <Route
            path="/workspace/sessions/:sessionId"
            element={
              <RetryableLazyRoute
                fallback={<AppRouteFallback />}
                loader={loadWorkspacePage}
              />
            }
          />
          <Route
            path="/workspace/chats/:threadId"
            element={
              <RetryableLazyRoute
                fallback={<AppRouteFallback />}
                loader={loadWorkspacePage}
              />
            }
          />
          <Route
            path="*"
            element={<Navigate to={defaultWorkspaceRoute} replace />}
          />
          </WorkspaceRoutes>
        </AccessGate>
      </RouteErrorBoundary>
      <StartupReadySignal />
    </>
  );
}

function AppRouteFallback() {
  const { t } = useTranslation("common");

  return (
    <div className="flex min-h-screen items-center justify-center [background:var(--workspace-shell-bg)] px-4 text-foreground">
      <div className="rounded-panel border border-border bg-surface-softer px-4 py-3 text-sm text-muted-foreground">
        {t("loading.page")}
      </div>
    </div>
  );
}
