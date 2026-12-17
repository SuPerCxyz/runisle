import { toast } from "sonner";
import { lazy, Suspense, useCallback, useEffect, useRef, useState } from "react";
import { Navigate, Route, Routes, useLocation } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { AccountPanel, PasswordChange, SignIn, type Identity } from "@/components/console-auth";
import { ApiClient, ApiError, type Actor, type ConsoleSession } from "@/lib/api";
import { ApiContext, usePreferences } from "@/lib/context";
import { Button } from "@/components/ui/button";
import { ConsoleShell } from "@/components/shell";
import { ProjectDetail, Projects } from "@/pages/projects";
import { OperationDetail, Operations } from "@/pages/operations";
import { RuntimeProviders, SandboxDetail, Sandboxes } from "@/pages/runtime";

const ProjectRetention = lazy(() => import("@/pages/project-retention"));
const Overview = lazy(() => import("@/pages/overview"));
const Snapshots = lazy(() => import("@/pages/snapshots"));
const SandboxNetwork = lazy(() => import("@/pages/sandbox-network"));
const NativeHosts = lazy(async () => ({ default: (await import("@/pages/hosts")).NativeHosts }));
const Volumes = lazy(() => import("@/pages/volumes"));
const NativeHostDetail = lazy(async () => ({ default: (await import("@/pages/hosts")).NativeHostDetail }));
const TenantDirectory = lazy(async () => ({ default: (await import("@/pages/access")).TenantDirectory }));
const MemberDirectory = lazy(async () => ({ default: (await import("@/pages/access")).MemberDirectory }));
const KeyDirectory = lazy(async () => ({ default: (await import("@/pages/access")).KeyDirectory }));
const TenantSettings = lazy(async () => ({ default: (await import("@/pages/admin")).TenantSettingsPage }));
const Audit = lazy(async () => ({ default: (await import("@/pages/admin")).Audit }));
const ImageCatalog = lazy(async () => ({ default: (await import("@/pages/image-catalog")).ImageCatalog }));
const BrowserProviders = lazy(async () => ({ default: (await import("@/pages/browser-providers")).BrowserProviders }));
const MCPConsole = lazy(async () => ({ default: (await import("@/pages/mcp")).MCPConsole }));
const ImageDetail = lazy(async () => ({ default: (await import("@/pages/image-catalog")).ImageDetail }));
const EnvironmentProfiles = lazy(async () => ({ default: (await import("@/pages/environment-profiles")).EnvironmentProfiles }));
const EnvironmentProfileDetail = lazy(async () => ({ default: (await import("@/pages/environment-profiles")).EnvironmentProfileDetail }));
const ProjectEnvironments = lazy(async () => ({ default: (await import("@/pages/project-environments")).ProjectEnvironments }));
const ProjectEnvironmentHistory = lazy(async () => ({ default: (await import("@/pages/project-environments")).ProjectEnvironmentHistory }));

type Session = { actor: Actor; api: ApiClient; account?: ConsoleSession };
type View = "loading" | "signin" | "ready" | "change" | "expired" | "changed" | "signing-out" | "unavailable" | "logout-failed";

export function App() {
  const { t } = usePreferences();
  const queryClient = useQueryClient();
  const location = useLocation();
  const requested: unknown = location.state?.returnPath;
  const returnPath = typeof requested === "string" && /^\/(?!\/)/.test(requested) && !requested.includes("\\") &&
    requested.split(/[?#]/)[0] !== "/login" ? requested : "/overview";
  const [enabled, setEnabled] = useState(window.location.protocol === "https:");
  const [view, setView] = useState<View>(enabled ? "loading" : "signin");
  const [session, setSession] = useState<Session>();
  const current = useRef<ApiClient | undefined>(undefined);

  const leave = useCallback((next: View) => {
    toast.dismiss();
    current.current?.close();
    current.current = undefined;
    queryClient.clear();
    setSession(undefined);
    setView(next);
  }, [queryClient]);

  const enter = useCallback(({ actor, account, key }: Identity) => {
    if (account && (!account.csrf_token || !account.username || typeof account.must_change_password !== "boolean" ||
        !Number.isFinite(Date.parse(account.expires_at)))) return leave("unavailable");
    const api = new ApiClient(account ? { csrf_token: account.csrf_token } : key!, () => {
      if (current.current === api) leave("expired");
    });
    current.current?.close();
    current.current = api;
    queryClient.clear();
    setSession({ actor: { tenant_id: actor.tenant_id, user_id: actor.user_id, role: actor.role }, api, account });
    setView(account?.must_change_password ? "change" : "ready");
  }, [leave, queryClient]);

  useEffect(() => {
    if (view !== "loading") return;
    const controller = new AbortController();
    ApiClient.restore(controller.signal).then((account) => {
      if (!controller.signal.aborted) enter({ actor: account, account });
    }).catch((error: unknown) => {
      if (controller.signal.aborted) return;
      if (error instanceof ApiError && error.status === 401) setView("signin");
      else if (error instanceof ApiError && [403, 404].includes(error.status)) {
        setEnabled(false);
        setView("signin");
      } else setView("unavailable");
    });
    return () => controller.abort();
  }, [enter, view]);

  useEffect(() => {
    const account = session?.account;
    if (!account || view !== "ready" && view !== "change") return;
    const controller = new AbortController();
    const revalidate = () => {
      if (document.hidden || controller.signal.aborted) return;
      void session.api.read<ConsoleSession>("/auth/session", controller.signal).then((actual) => {
        if (controller.signal.aborted || current.current !== session.api) return;
        if (actual.user_id !== account.user_id || actual.tenant_id !== account.tenant_id || actual.csrf_token !== account.csrf_token ||
          actual.role !== account.role || actual.must_change_password !== account.must_change_password) {
          leave("loading");
        }
      }).catch(() => {
        if (!controller.signal.aborted && current.current === session.api) leave("unavailable");
      });
    };
    const timer = window.setTimeout(() => leave("expired"), Math.max(0, Date.parse(account.expires_at) - Date.now()));
    const check = window.setInterval(revalidate, 30_000);
    document.addEventListener("visibilitychange", revalidate);
    window.addEventListener("pageshow", revalidate);
    return () => {
      controller.abort();
      window.clearTimeout(timer);
      window.clearInterval(check);
      document.removeEventListener("visibilitychange", revalidate);
      window.removeEventListener("pageshow", revalidate);
    };
  }, [session, leave, view]);

  const logout = async () => {
    if (!session?.account) return leave("signin");
    setView("signing-out");
    queryClient.clear();
    try {
      const result = await session.api.logout();
      if (!result.logged_out) throw new Error();
      if (current.current === session.api) leave("signin");
    } catch {
      if (current.current === session.api) setView("logout-failed");
    }
  };
  if (view === "loading" || view === "signing-out") return <AccountPanel>
    <p role="status">{view === "loading" ? t("正在验证登录状态", "Checking sign-in status") : t("正在退出登录", "Signing out")}</p>
  </AccountPanel>;
  if (view === "unavailable" || view === "logout-failed") return <AccountPanel>
    <p role="alert">{view === "logout-failed"
      ? t("未能确认退出。请保持页面打开并重试。", "Sign-out was not confirmed. Keep this page open and retry.")
      : t("暂时无法核实登录状态。请检查连接后重试。", "Cannot verify your session. Check the connection and retry.")}</p>
    <Button onClick={view === "logout-failed" ? logout : () => setView("loading")}>{t("重试", "Try again")}</Button>
    {view === "unavailable" && <Button variant="outline" onClick={() => { setEnabled(false); setView("signin"); }}>
      {t("使用 API Key 登录", "Sign in with an API key")}
    </Button>}
  </AccountPanel>;
  if (!session) {
    return (
      <Routes>
        <Route path="/login" element={<SignIn enabled={enabled} expired={view === "expired"} changed={view === "changed"} signedIn={enter} />} />
        <Route path="*" element={<Navigate to="/login" replace state={{ returnPath: location.pathname + location.search }} />} />
      </Routes>
    );
  }
  if (session.account && (view === "change" || session.account.must_change_password)) {
    return <PasswordChange account={session.account} api={session.api} logout={logout} changed={() => leave("changed")} cancel={() => setView("ready")} />;
  }

  return (
    <ApiContext.Provider value={session}>
      <Routes>
        <Route element={<ConsoleShell logout={logout} username={session.account?.username} changePassword={() => setView("change")} />}>
          <Route index element={<Navigate to="/overview" replace />} />
          <Route path="/overview" element={<Suspense fallback={<div className="page" role="status">{t("正在加载总览", "Loading overview")}</div>}><Overview /></Suspense>} />
          <Route path="/projects" element={<Projects />} />
          <Route path="/projects/:id" element={<ProjectDetail />} />
          <Route path="/projects/:id/deletion" element={<ProjectRetention key={location.pathname} />} />
          <Route path="/projects/:id/environments" element={<ProjectEnvironments />} />
          <Route path="/projects/:id/environment-history" element={<ProjectEnvironmentHistory />} />
          <Route path="/tenants" element={<TenantDirectory />} />
          <Route path="/users" element={<MemberDirectory />} />
          <Route path="/api-keys" element={<KeyDirectory />} />
          <Route path="/settings" element={<Suspense fallback={<div className="page" role="status">{t("正在加载设置", "Loading settings")}</div>}><TenantSettings /></Suspense>} />
          <Route path="/audit" element={<Suspense fallback={<div className="page" role="status">{t("正在加载审计日志", "Loading audit log")}</div>}><Audit /></Suspense>} />
          <Route path="/runtime-providers" element={<RuntimeProviders />} />
          <Route path="/hosts" element={<NativeHosts />} />
          <Route path="/volumes" element={<Volumes />} />
          <Route path="/hosts/:id" element={<NativeHostDetail />} />
          <Route path="/snapshots" element={<Snapshots />} />
          <Route path="/browser-providers" element={<BrowserProviders />} />
          <Route path="/mcp-console" element={<MCPConsole />} />
          <Route path="/templates" element={<Navigate replace to="/image-catalog?view=vm" />} />
          <Route path="/templates/:id" element={<Navigate replace to="/image-catalog?view=vm" />} />
          <Route path="/image-catalog" element={<ImageCatalog />} />
          <Route path="/image-catalog/:id" element={<ImageDetail />} />
          <Route path="/environment-profiles" element={<EnvironmentProfiles />} />
          <Route path="/environment-profiles/:id" element={<EnvironmentProfileDetail />} />
          <Route path="/sandboxes" element={<Sandboxes />} />
          <Route path="/lifecycle" element={<Sandboxes lifecycle />} />
          <Route path="/network-policies" element={<SandboxNetwork />} />
          <Route path="/sandboxes/:id" element={<SandboxDetail />} />
          <Route path="/operations" element={<Operations />} />
          <Route path="/operations/:id" element={<OperationDetail />} />
          <Route path="/login" element={<Navigate to={returnPath} replace />} />
          <Route path="/projects/:id/*" element={<Navigate to="/projects" replace />} />
          <Route path="/sandboxes/:id/*" element={<Navigate to="/sandboxes" replace />} />
          <Route path="*" element={<Navigate to="/overview" replace />} />
        </Route>
      </Routes>
    </ApiContext.Provider>
  );
}
