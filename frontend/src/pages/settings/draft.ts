import { bytes, fileInput, fileIssue, type DraftFile, type DraftVariable, type Personal, type Settings } from "./model";

export type Draft = {
  enabled: boolean;
  files: DraftFile[];
  variables: DraftVariable[];
  skipFiles: string[];
  skipVariables: string[];
};

export function draft(data?: Personal | Settings): Draft {
  const instance = data && "inherit_personal" in data ? data : undefined;
  return {
    enabled: instance ? instance.inherit_personal : data?.enabled ?? true,
    files: (data?.home_files ?? []).map(saved => ({ saved, path: saved.path, enabled: saved.enabled ?? true })),
    variables: (data?.variables ?? []).map(saved => ({ saved, name: saved.name, enabled: saved.enabled ?? true })),
    skipFiles: instance?.exclude_files ?? [],
    skipVariables: instance?.exclude_variables ?? [],
  };
}

export function encodeDraft(value: Draft, personal = false) {
  const flags = (enabled?: boolean) => personal ? { enabled: enabled !== false } : {};
  return {
    ...(personal ? { enabled: value.enabled } : {
      inherit_personal: value.enabled, exclude_files: value.skipFiles, exclude_variables: value.skipVariables,
    }),
    home_files: fileInput(value.files).map((f, i) => ({ ...f, ...flags(value.files[i].enabled) })),
    variables: value.variables.map(v => ({
      name: v.name, ...flags(v.enabled), ...(v.value === undefined ? { sha256: v.saved?.sha256 } : { value: v.value }),
    })),
  };
}

const reservedName = /(^|_)(PASS(WORD|WD)?|TOKEN|SECRET|AUTH(ORIZATION)?|CREDENTIALS?|KEY|COOKIE|BEARER|PRIVATE|CERT|PROXY_PASSWORD)(_|$)|^(BASH|LD_|DYLD_|RUNISLE_|GIT_|SSH_|SUDO_|ENV$|IFS$|PATH$|HOME$|TMPDIR$|TMP$|TEMP$|USER$|LOGNAME$|SHELL$|TERM$|PWD$|OLDPWD$|SHLVL$|PYTHON(HOME|STARTUP|INSPECT|BREAKPOINT)$|PIP_CONFIG_FILE$|NODE_OPTIONS$|PERL5OPT$|RUBYOPT$|JAVA_TOOL_OPTIONS$|PROMPT_COMMAND$|CDPATH$|GCONV_PATH$|LOCPATH$|GLIBC_TUNABLES$|BUNDLE_|SSLKEYLOGFILE$)/;
export function variableIssue(items: DraftVariable[]) {
  const sizes = items.map(v => v.value === undefined ? v.saved?.size_bytes ?? 0 : bytes(v.value));
  if (items.length > 32 || sizes.some(n => n > 2048) || sizes.reduce((a, b) => a + b, 0) > 16384) return "size";
  for (const { name, value } of items) {
    if (!/^[A-Z][A-Z0-9_]{0,63}$/.test(name) ||
      reservedName.test(name)) return "name";
    if (value !== undefined && (!value.trim() || /[\r\n\0\ufffd]|:\/\/[^/\s]*@|-----BEGIN |\b(bearer|basic)\s+\S+/i.test(value))) return "value";
  }
  if (new Set(items.map(v => v.name)).size !== items.length) return "duplicate";
}

// Check effective limits too. Local keys take precedence over inherited defaults.
export function effectiveIssue(value: Draft, profile?: Personal) {
  if (!value.enabled || !profile?.enabled) return;
  const inherited = draft(profile);
  const files = inherited.files.filter(f => f.enabled && !value.skipFiles.includes(f.path) && !value.files.some(x => x.path === f.path));
  const vars = inherited.variables.filter(v => v.enabled && !value.skipVariables.includes(v.name) && !value.variables.some(x => x.name === v.name));
  return fileIssue([...value.files, ...files]) || variableIssue([...value.variables, ...vars]);
}
export function invalidDraft(value: Draft, profile?: Personal) {
  return !!(fileIssue(value.files) || variableIssue(value.variables) || effectiveIssue(value, profile));
}
