import { PasswordInput } from "./password-input";
import { useId } from "react";
import { ApiError } from "@/lib/api";
import { usePreferences } from "@/lib/context";
import { Label } from "./ui/label";
import { Input } from "./ui/input";

export function UsernameField({ initial, setup }: { initial?: string; setup?: boolean }) {
  const { t } = usePreferences();
  const id = useId();
  return <div className="grid gap-2">
    <Label htmlFor={id}>{t("用户名", "Username")}</Label>
    <Input id={id} name="username" autoComplete={setup ? "off" : "username"} autoCapitalize="none"
      spellCheck={false} required defaultValue={initial} maxLength={32} aria-describedby={setup ? id + "-rules" : undefined} />
    {setup && <p id={id + "-rules"} className="text-sm text-muted-foreground">
      {t("使用 3–32 个字符，以小写字母开头，可含小写字母、数字、点、下划线和短横线。",
        "Use 3–32 lowercase letters, numbers, dots, underscores or hyphens. Start with a letter.")}
    </p>}
  </div>;
}

export function PasswordField({ label, name, hint }: { label: string; name: "current" | "next" | "confirm"; hint?: boolean }) {
  const id = useId();
  const { t } = usePreferences();
  return <div className="grid gap-2">
    <Label htmlFor={id}>{label}</Label>
    <PasswordInput id={id} name={name} autoComplete={name === "current" ? "current-password" : "new-password"}
      aria-describedby={hint ? id + "-rules" : undefined} required />
    {hint && <p id={id + "-rules"} className="text-sm text-muted-foreground">{t("使用 12–128 个字符，不能只含空白或包含控制字符。",
      "Use 12–128 characters. No control characters or spaces-only passwords.")}</p>}
  </div>;
}

export function validatePassword(next: string, confirm: string, current?: string) {
  if (next !== confirm) return "CONFIRM";
  if (next === current) return "SAME";
  if (Array.from(next).length < 12 || Array.from(next).length > 128 || !next.trim() || /[\p{Cc}\p{Cs}]/u.test(next)) return "FORMAT";
}

export function credentialError(error: unknown) {
  if (error instanceof ApiError) {
    if (error.status === 429) return "LOGIN_RATE_LIMITED";
    if (error.status === 401) return "UNAUTHORIZED";
    if (error.status < 500) return error.code;
  }
  return "UNCERTAIN";
}

export function CredentialNotice({ code }: { code?: string }) {
  const { t } = usePreferences();
  if (!code) return null;
  const messages: Record<string, [string, string]> = {
    UNAUTHORIZED: ["用户名或密码不正确。", "Invalid username or password."],
    LOGIN_RATE_LIMITED: ["尝试次数过多，请稍后再试。", "Too many attempts. Try again later."],
    PASSWORD_MISMATCH: ["当前密码不正确。", "The current password is incorrect."],
    USERNAME_TAKEN: ["该用户名已被使用。", "This username is already in use."],
    USERNAME: ["请按照提示填写用户名。", "Check the username format."],
    FORBIDDEN: ["此账户或当前连接不支持该操作。", "This action is unavailable for this account or connection."],
    STALE_VERSION: ["成员信息已更新。请关闭对话框，刷新成员后再操作。", "Member details changed. Close the dialog and refresh before continuing."],
    INVALID_ARGUMENT: ["请检查用户名与密码格式。", "Check the username and password requirements."],
    CONFIRM: ["两次输入的密码不一致。", "Passwords do not match."],
    SAME: ["新密码不能与当前密码相同。", "Choose a password different from your current one."],
    FORMAT: ["密码格式不符合要求。", "Check the password requirements."],
    UNCERTAIN: ["未能确认结果。请刷新并核实当前状态，避免重复提交。", "Result unconfirmed. Refresh to verify the current state before submitting again."],
  };
  return <p role="alert" className="text-sm text-destructive">{t(...(messages[code] ?? messages.FORBIDDEN))}</p>;
}
