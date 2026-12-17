import { useState, type FormEvent, type ReactNode } from "react";
import { Boxes, LoaderCircle } from "lucide-react";
import { ApiClient, type Actor, type ConsoleSession } from "@/lib/api";
import { usePreferences } from "@/lib/context";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import { ErrorPanel } from "./page";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "./ui/card";
import { PasswordInput } from "./password-input";
import { PreferencesActions, SignOutDialog } from "./shell";
import { CredentialNotice, PasswordField, UsernameField, credentialError, validatePassword } from "./password-fields";

export type Identity = { actor: Actor; key?: string; account?: ConsoleSession };

export function AccountPanel({ title, description, children }: { title?: string; description?: string; children: ReactNode }) {
  return <main className="container grid min-h-svh max-w-none grid-cols-1 items-center justify-center px-4">
    <div className="absolute top-3 end-4 flex items-center gap-1"><PreferencesActions /></div>
    <div className="mx-auto flex w-full max-w-sm flex-col justify-center space-y-2 pt-16 pb-8">
      <div className="mb-4 flex items-center justify-center">
        <Boxes aria-hidden="true" className="me-2 size-6" />
        <span className="font-manrope text-xl font-medium">RunIsle</span>
      </div>
      <Card className="max-w-sm gap-4">
        {title && <CardHeader>
          <CardTitle className="text-lg tracking-tight"><h1>{title}</h1></CardTitle>
          {description && <CardDescription>{description}</CardDescription>}
        </CardHeader>}
        <CardContent className="grid gap-4 text-sm">{children}</CardContent>
      </Card>
    </div>
  </main>;
}

export function SignIn({ enabled, expired, changed, signedIn }: {
  enabled: boolean; expired: boolean; changed: boolean; signedIn: (value: Identity) => void;
}) {
  const { t } = usePreferences();
  const [password, setPassword] = useState(enabled);
  const [pending, setPending] = useState(false);
  const [problem, setProblem] = useState<unknown>();
  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const form = event.currentTarget;
    const data = new FormData(form);
    setPending(true);
    setProblem(undefined);
    try {
      if (password) {
        const account = await ApiClient.login(String(data.get("username")), String(data.get("current")));
        signedIn({ actor: account, account });
      } else {
        const key = String(data.get("key")).trim();
        const actor = await new ApiClient(key).read<Actor>("/me");
        signedIn({ actor, key });
      }
    } catch (error) {
      setProblem(error);
    } finally {
      form.querySelectorAll<HTMLInputElement>('input[name="current"], input[name="key"]').forEach((field) => { field.value = ""; });
      setPending(false);
    }
  }
  return <AccountPanel title={t("登录控制台", "Sign in to the console")} description={password
      ? t("使用管理员分配的用户名和密码。", "Use the username and password assigned by your administrator.")
      : t("输入为此租户签发的 API Key。", "Enter an API key issued for this tenant.")}>
    {expired && <p className="text-sm text-destructive" role="alert">{t("登录已过期，请重新验证。", "Your session expired. Sign in again.")}</p>}
    {changed && <p role="status" className="text-sm">{t("密码已修改，请使用新密码登录。", "Password changed. Sign in with your new password.")}</p>}
    <form key={String(password)} onSubmit={submit} className="grid gap-4">
      {password ? <>
        <UsernameField />
        <PasswordField name="current" label={t("密码", "Password")} />
      </> : <div className="grid gap-2">
        <Label htmlFor="api-key">API Key</Label>
        <PasswordInput id="api-key" name="key" autoComplete="off" required />
      </div>}
      {problem !== undefined && (password ? <CredentialNotice code={credentialError(problem)} /> : <ErrorPanel error={problem} />)}
      <Button type="submit" disabled={pending}>
        {pending && <LoaderCircle className="motion-safe:animate-spin" aria-hidden="true" />}{pending ? t("正在验证", "Verifying") : t("登录", "Sign in")}
      </Button>
      {enabled && <Button type="button" variant="outline" disabled={pending} onClick={() => {
        setProblem(undefined);
        setPassword(!password);
      }}>{password ? t("使用 API Key 登录", "Sign in with an API key") : t("使用用户名登录", "Sign in with a username")}</Button>}
    </form>
  </AccountPanel>;
}

export function PasswordChange({ account, api, changed, cancel, logout }: {
  account: ConsoleSession; api: ApiClient; changed: () => void; cancel: () => void; logout: () => void;
}) {
  const { t } = usePreferences();
  const [confirm, setConfirm] = useState(false);
  const [pending, setPending] = useState(false);
  const [problem, setProblem] = useState<string>();
  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending || problem === "UNCERTAIN") return;
    const form = event.currentTarget;
    const data = new FormData(form);
    const current = String(data.get("current"));
    const next = String(data.get("next"));
    const validation = validatePassword(next, String(data.get("confirm")), current);
    if (validation) return setProblem(validation);
    setPending(true);
    setProblem(undefined);
    try {
      const response = await api.changePassword(current, next);
      if (!response.changed) throw new Error();
      changed();
    } catch (error) {
      setProblem(credentialError(error));
    } finally {
      form.reset();
      setPending(false);
    }
  }
  return <AccountPanel title={account.must_change_password ? t("首次登录，请修改密码", "Set your password to continue") : t("修改密码", "Change password")}
      description={t("修改后需重新登录。", "Sign in again after changing your password.")}>
    <form onSubmit={submit} className="grid gap-4">
      <label className="grid gap-1 text-sm">{t("用户名", "Username")}
        <Input className="h-10" name="username" autoComplete="username" readOnly value={account.username} /></label>
      <PasswordField name="current" label={t("当前密码", "Current password")} />
      <PasswordField name="next" label={t("新密码", "New password")} hint />
      <PasswordField name="confirm" label={t("确认新密码", "Confirm new password")} />
      <CredentialNotice code={problem} />
      <Button type="submit" disabled={pending || problem === "UNCERTAIN"}>{t("保存新密码", "Save new password")}</Button>
      {problem === "UNCERTAIN" && <Button type="button" onClick={() => window.location.reload()}>{t("刷新状态", "Refresh status")}</Button>}
      {!account.must_change_password && <Button type="button" disabled={pending} variant="outline" onClick={cancel}>{t("取消", "Cancel")}</Button>}
      <Button type="button" disabled={pending} variant="ghost" data-sign-out-trigger onClick={() => setConfirm(true)}>{t("退出登录", "Sign out")}</Button>
    </form>
    <SignOutDialog open={confirm} onOpenChange={setConfirm} logout={logout} />
  </AccountPanel>;
}
